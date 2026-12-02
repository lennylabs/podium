package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/lennylabs/podium/pkg/registry/projection"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// ReleaseOldVectorID runs after every write of a row's vector under its new
// ID on a managed backend whose IDs the per-layer keys changed. For an
// artifact row that holds a re-key entry it deletes the vector under the
// row's old ID and then the entry, so the drain never moves the older vector
// over the newer one. For a DOMAIN.md row it deletes the vector under the
// old ID on a backend where an earlier build wrote per-layer DOMAIN.md
// vectors under other IDs, so a full re-embed leaves one vector per layer and
// path. It deletes no old ID of an artifact row without an entry: after the
// capture another layer's copy of the version can hold an entry whose old ID
// is the same, and only that entry's drain or purge deletes it. A failed
// delete fails the write's caller, which retries it.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func ReleaseOldVectorID(ctx context.Context, st store.VectorRekey, vec vector.Provider, tenantID, layerID, artifactID, version string) error {
	old, ok := vector.OldIDsOf(vec)
	if !ok {
		return nil
	}
	if IsDomainVectorVersion(version) {
		if !old.DomainOldIDs() {
			return nil
		}
		if err := old.DeleteOldID(ctx, tenantID, layerID, artifactID, version); err != nil {
			return fmt.Errorf("vector delete of the old ID: %w", err)
		}
		return nil
	}
	pending, err := st.VectorRekeyPending(ctx, tenantID, layerID, artifactID, version)
	if err != nil || !pending {
		return err
	}
	if err := old.DeleteOldID(ctx, tenantID, layerID, artifactID, version); err != nil {
		return fmt.Errorf("vector delete of the old ID: %w", err)
	}
	return st.DeleteVectorRekey(ctx, tenantID, layerID, artifactID, version)
}

// RekeyResult counts what one drain pass did with its entries.
type RekeyResult struct {
	// Moved entries had their vector written under the new ID.
	Moved int
	// Queued entries queued their row for an embedding.
	Queued int
	// Dropped entries had no row; their old ID was deleted.
	Dropped int
	// Failed entries stay for a later pass.
	Failed int
}

// DrainVectorRekey takes up to limit entries of the re-key work list on a
// managed backend whose IDs the per-layer keys changed, and returns what it
// did. Each entry runs under entryTimeout when it is positive, so one hung
// backend call does not hold the pass. An entry whose step fails stays for a
// later pass. A backend without old IDs has no work list to drain.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func (r *Registry) DrainVectorRekey(ctx context.Context, limit int, entryTimeout time.Duration) (RekeyResult, error) {
	var res RekeyResult
	old, ok := vector.OldIDsOf(r.vector)
	if !ok {
		return res, nil
	}
	entries, err := r.nextRekeyEntries(ctx, limit)
	if err != nil {
		return res, fmt.Errorf("vector re-key: list entries: %w", err)
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		ectx, cancel := ctx, context.CancelFunc(func() {})
		if entryTimeout > 0 {
			ectx, cancel = context.WithTimeout(ctx, entryTimeout)
		}
		err := r.rekeyEntry(ectx, old, e, &res)
		cancel()
		if err != nil {
			res.Failed++
			log.Printf("vector re-key: %s@%s in layer %s of tenant %s: %v; the entry stays for a later pass",
				e.ArtifactID, e.Version, e.Layer, e.TenantID, err)
		}
	}
	return res, nil
}

// rekeyCursor is where the next drain pass continues the work list, so the
// entries that fail on every pass cannot hold the pass back from the entries
// after them: each pass takes the next window of entries in key order and,
// at the end of the list, starts again from the first. A zero cursor starts
// at the first entry. The registry keeps it per process.
type rekeyCursor struct {
	mu   sync.Mutex
	last *store.VectorRekeyEntry
}

// nextRekeyEntries returns the next window of up to limit entries after the
// cursor, from the first entry when the cursor reached the end, and moves
// the cursor to the window's last entry. A limit below 1 lists every entry
// and keeps no cursor.
func (r *Registry) nextRekeyEntries(ctx context.Context, limit int) ([]store.VectorRekeyEntry, error) {
	if limit < 1 {
		return r.store.ListVectorRekey(ctx, nil, 0)
	}
	r.rekey.mu.Lock()
	defer r.rekey.mu.Unlock()
	entries, err := r.store.ListVectorRekey(ctx, r.rekey.last, limit)
	if err == nil && len(entries) == 0 && r.rekey.last != nil {
		entries, err = r.store.ListVectorRekey(ctx, nil, limit)
	}
	if err != nil {
		return nil, err
	}
	r.rekey.last = nil
	if len(entries) > 0 {
		last := entries[len(entries)-1]
		r.rekey.last = &last
	}
	return entries, nil
}

// rekeyEntry takes one entry in three steps. It first checks that the row
// the entry was captured from exists; when it does not, it deletes the old ID
// and the entry and writes nothing. Otherwise it writes the vector stored
// under the old ID under the new ID with the row's layer, or, when the old ID
// holds none and the new ID holds none either, queues the row for an
// embedding. Last, it deletes the old ID and then, in the transaction that
// removes the entry, checks the row again, and deletes the new vector as well
// when the row went between the steps. A step that fails before the entry is
// removed keeps the entry for a later pass. A row whose entry a newer write removed while the
// move ran, so that the move may have replaced the newer vector, is queued
// for an embedding.
func (r *Registry) rekeyEntry(ctx context.Context, old vector.OldIDs, e store.VectorRekeyEntry, res *RekeyResult) error {
	exists, err := r.store.VectorRekeyRowExists(ctx, e)
	if err != nil {
		return fmt.Errorf("check the row: %w", err)
	}
	if !exists {
		if err := r.deleteOldID(ctx, old, e); err != nil {
			return err
		}
		if _, _, err := r.store.FinishVectorRekey(ctx, e); err != nil {
			return err
		}
		res.Dropped++
		return nil
	}
	// A vector already under the new ID, which an earlier build or a newer
	// write put there, is kept: the old vector is never moved over it.
	present := r.newVectorPresent(ctx, e)
	moved := false
	if !present {
		if moved, err = r.moveOldVector(ctx, old, e); err != nil {
			return err
		}
		// When the old ID holds no vector either, the row is queued before the
		// entry is removed, so a failed queueing keeps the entry for a later
		// pass.
		if !moved {
			if err := r.queueEmbedding(ctx, e, res); err != nil {
				return err
			}
		}
	}
	// The old ID is deleted before the transaction that removes the entry, so
	// a failed delete keeps the entry for a later pass. It belongs to this
	// entry alone, because the capture ran while the transitional index kept
	// one artifact version in one layer, so the delete reaches no vector of
	// another copy; when a newer write or a purge removed the entry, it
	// deleted the old ID already and this delete is a no-op.
	if err := r.deleteOldID(ctx, old, e); err != nil {
		return err
	}
	entry, row, err := r.store.FinishVectorRekey(ctx, e)
	if err != nil {
		return err
	}
	if !row && moved {
		// The row went between the check and the removal, so no row needs
		// the vector the move wrote.
		if err := r.vector.Delete(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version); err != nil {
			return fmt.Errorf("delete the moved vector of a removed row: %w", err)
		}
	}
	switch {
	case !moved:
		if present {
			res.Moved++
		}
	case !row:
		res.Dropped++
	case !entry:
		// A newer write removed the entry while the move ran, so the move
		// may have replaced the newer vector: queue the row so its current
		// vector is written again.
		return r.queueEmbedding(ctx, e, res)
	default:
		res.Moved++
	}
	return nil
}

// deleteOldID deletes the vector under the entry's old ID.
func (r *Registry) deleteOldID(ctx context.Context, old vector.OldIDs, e store.VectorRekeyEntry) error {
	if err := old.DeleteOldID(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version); err != nil {
		return fmt.Errorf("delete the old vector: %w", err)
	}
	return nil
}

// moveOldVector writes the vector under the entry's old ID under its new ID,
// and reports false when the old ID holds no vector.
func (r *Registry) moveOldVector(ctx context.Context, old vector.OldIDs, e store.VectorRekeyEntry) (bool, error) {
	vec, err := old.OldVector(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version)
	if errors.Is(err, vector.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the old vector: %w", err)
	}
	if err := old.MoveVector(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version, vec); err != nil {
		return false, fmt.Errorf("write the new vector: %w", err)
	}
	return true, nil
}

// newVectorPresent reports whether the row's new ID already holds a vector,
// as on Pinecone, where an earlier build wrote the prefixed ID that the
// per-layer key keeps, so the row needs no embedding.
func (r *Registry) newVectorPresent(ctx context.Context, e store.VectorRekeyEntry) bool {
	reader, ok := r.vector.(vector.VectorReader)
	if !ok {
		return false
	}
	_, _, err := reader.StoredVector(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version)
	return err == nil
}

// queueEmbedding queues the entry's row in the outbox for an embedding when
// the store serves it. A row that is soft-deleted or gone needs no vector.
func (r *Registry) queueEmbedding(ctx context.Context, e store.VectorRekeyEntry, res *RekeyResult) error {
	ob, ok := r.store.(store.VectorOutbox)
	if !ok {
		return nil
	}
	m, err := r.store.GetManifest(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the row to queue it: %w", err)
	}
	text := projection.Artifact(r.withProjectionFields(m))
	if err := ob.EnqueueVectorPending(ctx, store.VectorPending{
		TenantID: e.TenantID, Layer: e.Layer, ArtifactID: e.ArtifactID, Version: e.Version, Text: text,
	}); err != nil {
		return fmt.Errorf("queue the row for an embedding: %w", err)
	}
	res.Queued++
	return nil
}

// reembedDomainRecords re-embeds each DOMAIN.md record into the domain index
// and counts it in res.
func (r *Registry) reembedDomainRecords(ctx context.Context, recs []store.DomainRecord, res *ReembedResult) {
	for _, dr := range recs {
		res.Total++
		err := r.embedAndUpsertDomain(ctx, dr)
		if err == nil {
			// Spec: §4.7 (Domain embeddings) — the embedding now holds the
			// record's text, so its pending deletion is cleared.
			err = r.store.SetDomainEmbeddingPending(ctx, dr.TenantID, store.DomainKey{Layer: dr.Layer, Path: dr.Path}, false)
		}
		if err != nil {
			res.Failed = append(res.Failed, ReembedFailure{ArtifactID: dr.Path, Version: DomainVectorVersion(dr.Layer), Reason: err.Error()})
			continue
		}
		res.Succeeded++
	}
}
