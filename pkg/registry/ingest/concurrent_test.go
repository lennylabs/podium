package ingest_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7, §7.3.1 (Ingest cases, Removed artifacts) — concurrent ingest
// cycles of one layer that store the same content_hash produce exactly one
// artifact.published event and one accepted version, however the cycles
// interleave. Each cycle claims the layer before it ingests, as every
// registry cycle does: cycles on different replicas meet in the store, and a
// later claim supersedes an earlier one at its next write. A cycle that wrote
// the version while its claim was the latest accepted it; a later cycle reads
// that row and counts the version unchanged (Idempotent); a superseded cycle
// stops at the write its claim fails. Without claims, two cycles could both
// read no row and both put the same bytes, and the store's no-op second put
// reports nothing that tells the second cycle it stored nothing, so both
// counted the version accepted and published it; the registry never runs
// such overlapping unclaimed cycles of one layer.
func TestIngest_ConcurrentSameContentEmitsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local"}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	files := fstest.MapFS{
		"x/ARTIFACT.md": &fstest.MapFile{
			Data: []byte("---\ntype: agent\nversion: 1.0.0\ndescription: x\nsensitivity: low\n---\n\nbody\n"),
		},
	}

	const goroutines = 8
	var publishedCount atomic.Int64
	var auditCount atomic.Int64
	var acceptedSum atomic.Int64

	// Start all goroutines at once via a barrier so the cycles' claims and
	// writes interleave as much as they can.
	ready := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ready
			claim := fmt.Sprintf("cycle-%d", i)
			if _, _, err := st.ClaimLayerIngest(ctx, "t", "L", claim); err != nil {
				t.Errorf("ClaimLayerIngest: %v", err)
				return
			}
			res, err := ingest.Ingest(ctx, st, ingest.Request{
				TenantID:    "t",
				LayerID:     "L",
				Files:       files,
				IngestClaim: claim,
				PublishEvent: func(_ context.Context, _ core.EventScope, typ string, _ map[string]any) {
					if typ == "artifact.published" {
						publishedCount.Add(1)
					}
				},
				AuditEmit: func(typ, _ string, _ map[string]string) {
					if typ == "artifact.published" {
						auditCount.Add(1)
					}
				},
			})
			if err != nil {
				t.Errorf("Ingest: %v", err)
				return
			}
			// A cycle counts the version once, as accepted or unchanged,
			// unless a later claim superseded it before its write.
			if n := res.Accepted + res.Idempotent; n > 1 || (n == 0 && !res.Superseded) {
				t.Errorf("%s: accepted %d, idempotent %d, superseded %v; want the version counted once or the cycle superseded",
					claim, res.Accepted, res.Idempotent, res.Superseded)
			}
			acceptedSum.Add(int64(res.Accepted))
		}()
	}
	close(ready)
	wg.Wait()

	if acceptedSum.Load() != 1 {
		t.Errorf("Accepted across all cycles = %d, want exactly 1. "+
			"This indicates the ingest pipeline published the same content twice.",
			acceptedSum.Load())
	}
	if publishedCount.Load() != 1 {
		t.Errorf("artifact.published events = %d, want 1 (concurrent ingests of identical "+
			"content must not double-emit)", publishedCount.Load())
	}
	if auditCount.Load() != 1 {
		t.Errorf("artifact.published audit emissions = %d, want 1", auditCount.Load())
	}
	if _, err := st.GetManifest(ctx, "t", "L", "x", "1.0.0"); err != nil {
		t.Errorf("GetManifest after the cycles: %v, want the version stored", err)
	}
}

// Spec: §4.7 — concurrent ingests with DIFFERENT content_hash for the
// same (id, version) must accept exactly one and report the rest as
// Conflicts (immutability violation), regardless of which goroutine
// wins the race.
func TestIngest_ConcurrentDifferentContentOneAcceptsRestConflict(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}

	const goroutines = 8
	var publishedCount atomic.Int64
	var acceptedSum atomic.Int64
	var conflictSum atomic.Int64

	ready := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		// Each goroutine ingests the same (id, version) but with a
		// different body so the content_hash differs.
		body := []byte("---\ntype: agent\nversion: 1.0.0\ndescription: x\nsensitivity: low\n---\n\nbody variant\n")
		body[len(body)-2] = byte('A' + i) // perturb to ensure distinct hashes
		files := fstest.MapFS{
			"x/ARTIFACT.md": &fstest.MapFile{Data: body},
		}
		go func() {
			defer wg.Done()
			<-ready
			res, err := ingest.Ingest(context.Background(), st, ingest.Request{
				TenantID: "t",
				LayerID:  "L",
				Files:    files,
				PublishEvent: func(_ context.Context, _ core.EventScope, typ string, _ map[string]any) {
					if typ == "artifact.published" {
						publishedCount.Add(1)
					}
				},
			})
			if err != nil {
				t.Errorf("Ingest: %v", err)
				return
			}
			acceptedSum.Add(int64(res.Accepted))
			conflictSum.Add(int64(len(res.Conflicts)))
		}()
	}
	close(ready)
	wg.Wait()

	if acceptedSum.Load() != 1 {
		t.Errorf("Accepted across all goroutines = %d, want exactly 1 "+
			"(immutability invariant: same (id, version) with different bytes "+
			"must accept only the first)", acceptedSum.Load())
	}
	if acceptedSum.Load()+conflictSum.Load() != goroutines {
		t.Errorf("Accepted (%d) + Conflicts (%d) = %d, want %d",
			acceptedSum.Load(), conflictSum.Load(),
			acceptedSum.Load()+conflictSum.Load(), goroutines)
	}
	if publishedCount.Load() != 1 {
		t.Errorf("artifact.published events = %d, want 1", publishedCount.Load())
	}
}
