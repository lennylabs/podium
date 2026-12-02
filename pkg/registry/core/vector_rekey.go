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

// MarkVectorRekey runs before every write of an artifact row's vector under
// its new ID: it marks the row's re-key entry, when one exists, so a drain
// whose last step comes after the mark queues the row and the queued
// embedding writes the current vector after the drain's move. A DOMAIN.md row
// holds no entry.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func MarkVectorRekey(ctx context.Context, st store.VectorRekey, tenantID, layerID, artifactID, version string) error {
	if IsDomainVectorVersion(version) {
		return nil
	}
	if err := st.MarkVectorRekey(ctx, tenantID, layerID, artifactID, version); err != nil {
		return fmt.Errorf("mark the re-key entry: %w", err)
	}
	return nil
}

// ReleaseOldVectorID runs after every successful write of a row's vector
// under its new ID. For an artifact row that holds a re-key entry it deletes,
// on a managed backend whose IDs the per-layer keys changed, the vector under
// the row's old ID, and then, on every backend, the entry, so on pgvector and
// sqlite-vec the entries wait only for the rows no write reached. For a
// DOMAIN.md row it deletes the vector under the old ID on a backend where an
// earlier build wrote per-layer DOMAIN.md vectors under other IDs, so a full
// re-embed leaves one vector per layer and path. It deletes no old ID of an
// artifact row without an entry: after the capture another layer's copy of
// the version can hold an entry whose old ID is the same, and only that
// entry's drain or purge deletes it. A failed delete fails the write's
// caller, which retries it, and the entry stays marked.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func ReleaseOldVectorID(ctx context.Context, st store.VectorRekey, vec vector.Provider, tenantID, layerID, artifactID, version string) error {
	old, managed := vector.OldIDsOf(vec)
	if IsDomainVectorVersion(version) {
		if !managed || !old.DomainOldIDs() {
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
	if managed {
		if err := old.DeleteOldID(ctx, tenantID, layerID, artifactID, version); err != nil {
			return fmt.Errorf("vector delete of the old ID: %w", err)
		}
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

// rekeyEntry takes one entry in the §13.4 steps:
//
//  1. When the row the entry was captured from is gone, it deletes the old
//     ID and the entry and writes nothing.
//  2. Otherwise it keeps a vector the new ID already holds, or writes the
//     vector stored under the old ID under the new ID, or, when the old ID
//     holds none, queues the row for an embedding.
//  3. It deletes the old ID.
//  4. FinishVectorRekey reads the entry and the rows again in the transaction
//     that removes the entry, and queues the row that holds the entry's key
//     when the entry is marked or gone or when its row was replaced.
//  5. When the row went in the meantime, it deletes the vector under the new
//     ID and then queues the row that holds the key at that time again.
//
// A step that fails before step 4 keeps the entry for a later pass.
func (r *Registry) rekeyEntry(ctx context.Context, old vector.OldIDs, e store.VectorRekeyEntry, res *RekeyResult) error {
	exists, err := r.store.VectorRekeyRowExists(ctx, e)
	if err != nil {
		return fmt.Errorf("check the row: %w", err)
	}
	if !exists {
		if err := r.deleteOldID(ctx, old, e); err != nil {
			return err
		}
		if err := r.store.DeleteVectorRekey(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version); err != nil {
			return fmt.Errorf("delete the entry: %w", err)
		}
		res.Dropped++
		return nil
	}
	written, queued, err := r.writeNewVector(ctx, old, e)
	if err != nil {
		return err
	}
	if err := r.deleteOldID(ctx, old, e); err != nil {
		return err
	}
	texts, err := r.rowTexts(ctx, e)
	if err != nil {
		return err
	}
	f, err := r.store.FinishVectorRekey(ctx, e, texts)
	if err != nil {
		return fmt.Errorf("remove the entry: %w", err)
	}
	if !f.Row {
		res.Dropped++
		return r.replaceRemovedRowVector(ctx, e)
	}
	switch {
	case queued || f.Queued:
		res.Queued++
	case written:
		res.Moved++
	}
	return nil
}

// writeNewVector is step 2: it keeps a vector the new ID already holds, as on
// Pinecone, where an earlier build wrote the prefixed ID that the per-layer
// key keeps, or as a later write put there, so the old vector is never
// written over it; otherwise it moves the old vector, or queues the row when
// the old ID holds none. It reports whether the new ID holds a vector and
// whether it queued the row.
func (r *Registry) writeNewVector(ctx context.Context, old vector.OldIDs, e store.VectorRekeyEntry) (bool, bool, error) {
	if r.newVectorPresent(ctx, e) {
		return true, false, nil
	}
	moved, err := r.moveOldVector(ctx, old, e)
	if err != nil || moved {
		return moved, false, err
	}
	// The row is queued before the entry is removed, so a failed queueing
	// keeps the entry for a later pass.
	queued, err := r.queueEmbedding(ctx, e)
	return false, queued, err
}

// replaceRemovedRowVector is step 5: the entry's row went between the steps,
// so it deletes the vector under the new ID, which the move or another write
// put there, and then queues again the row that now holds the entry's layer,
// artifact ID, and version, so that row's embedding follows the deletion.
func (r *Registry) replaceRemovedRowVector(ctx context.Context, e store.VectorRekeyEntry) error {
	if err := r.vector.Delete(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version); err != nil {
		return fmt.Errorf("delete the vector of a removed row: %w", err)
	}
	_, err := r.queueEmbedding(ctx, e)
	return err
}

// rowTexts returns the embedding text of the served row that holds the
// entry's layer, artifact ID, and version, keyed by its content hash, for
// FinishVectorRekey to queue.
func (r *Registry) rowTexts(ctx context.Context, e store.VectorRekeyEntry) (map[string]string, error) {
	m, err := r.store.GetManifest(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version)
	if errors.Is(err, store.ErrNotFound) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the row: %w", err)
	}
	return map[string]string{m.ContentHash: projection.Artifact(r.withProjectionFields(m))}, nil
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

// queueEmbedding queues for an embedding the served row that holds the
// entry's layer, artifact ID, and version, and reports whether it queued
// one. A row that is soft-deleted or gone needs no vector.
func (r *Registry) queueEmbedding(ctx context.Context, e store.VectorRekeyEntry) (bool, error) {
	ob, ok := r.store.(store.VectorOutbox)
	if !ok {
		return false, nil
	}
	m, err := r.store.GetManifest(ctx, e.TenantID, e.Layer, e.ArtifactID, e.Version)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the row to queue it: %w", err)
	}
	text := projection.Artifact(r.withProjectionFields(m))
	if err := ob.EnqueueVectorPending(ctx, store.VectorPending{
		TenantID: e.TenantID, Layer: e.Layer, ArtifactID: e.ArtifactID, Version: e.Version, Text: text,
	}); err != nil {
		return false, fmt.Errorf("queue the row for an embedding: %w", err)
	}
	return true, nil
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
