package server_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// raceSkill is a SKILL.md whose body a leak would carry.
const raceSkill = "---\nname: %s\ndescription: Quarterly plan for the acquisition target.\n---\n\nALICE-SKILL-SECRET body.\n"

// writeSkills writes one skill package per ID under root.
func writeSkills(t *testing.T, root string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		dir := filepath.Join(root, filepath.FromSlash(id))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(dir)
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(fmt.Sprintf(raceSkill, name)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ingestClaimed claims layerID and runs one ingest cycle of dir, calling
// onFirstWrite after the cycle's claim check, which is where an unregister
// that races the cycle lands.
func ingestClaimed(t *testing.T, st store.Store, layerID, dir string, onFirstWrite func()) (*ingest.Result, error) {
	t.Helper()
	ctx := context.Background()
	claim, _, _, err := ingest.ClaimLayer(ctx, st, "t", layerID)
	if err != nil {
		return nil, err
	}
	return ingest.Ingest(ctx, st, ingest.Request{
		TenantID: "t", LayerID: layerID, Files: os.DirFS(dir), IngestClaim: claim,
		Linter: &lint.Linter{}, OnFirstWrite: onFirstWrite,
	})
}

// liveRowsOf returns the IDs of the rows layerID holds that are not
// soft-deleted, read without the read filters.
func liveRowsOf(t *testing.T, st store.Store, layerID string) []string {
	t.Helper()
	rows, err := st.ListManifestsIncludingDeleted(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		if r.Layer == layerID && r.DeletedAt == nil {
			ids = append(ids, r.ArtifactID)
		}
	}
	return ids
}

// TestIngest_UnregisterRacingCycleLeavesNoLiveRow unregisters a layer while
// its ingest cycle runs, after the cycle checked its claim and before it
// stores a version: the cycle stores nothing more, so the layer holds no live
// row, the purge removes every row it held, and a principal who registers the
// ID afterwards is served none of the earlier skills. It runs over memory and
// SQLite.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func TestIngest_UnregisterRacingCycleLeavesNoLiveRow(t *testing.T) {
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := lifecycleEndpoint(t, st)
			registerGitLayer(t, base, "alice", "notes")
			dir := t.TempDir()
			writeSkills(t, dir, "private/plans/acquire")
			if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
				t.Fatalf("first cycle: %v", err)
			}
			// The second cycle also inserts a new version, so the race
			// covers both an insert and a restore of the tombstoned row.
			writeSkills(t, dir, "private/plans/newer")
			res, err := ingestClaimed(t, st, "notes", dir, func() {
				if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
					t.Errorf("unregister: %d %s", code, body)
				}
			})
			if err != nil {
				t.Fatalf("racing cycle: %v", err)
			}
			live := liveRowsOf(t, st, "notes")
			if _, err := storetest.PurgeExpired(ctx, st, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			afterPurge, err := st.ListManifestsIncludingDeleted(ctx, "t")
			if err != nil {
				t.Fatal(err)
			}
			registerGitLayer(t, base, "bob", "notes")
			reg, err := core.New(st, "t", nil).WithLayerRows(ctx, "t")
			if err != nil {
				t.Fatal(err)
			}
			bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
			_, loadErr := reg.LoadArtifact(ctx, bob, "private/plans/acquire", core.LoadArtifactOptions{})
			got := fmt.Sprintf("superseded=%v live=%v rows-after-purge=%d bob-loads=%v",
				res.Superseded, live, len(afterPurge), loadErr == nil)
			if want := "superseded=true live=[] rows-after-purge=0 bob-loads=false"; got != want {
				t.Errorf("ingest racing an unregister:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// TestIngest_UnregisterRacingCycleStress runs a cycle that stores many new
// versions and, once the cycle passed its claim check, an unregister of its
// layer alongside the cycle's puts, many times over: wherever the unregister
// lands among the puts, the unregistered layer holds no live row afterwards.
// Run it under -race.
//
// Spec: §7.3.1 (Removed artifacts)
func TestIngest_UnregisterRacingCycleStress(t *testing.T) {
	const rounds = 25
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = fmt.Sprintf("plans/p%02d", i)
	}
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSkills(t, dir, ids...)
			var leaks []string
			for i := range rounds {
				id := fmt.Sprintf("l%d", i)
				if err := st.PutLayerConfig(context.Background(), store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: dir, Organization: true}); err != nil {
					t.Fatal(err)
				}
				// Each round's layer contributes the same IDs, so the earlier
				// rounds' layers must not be live or every put collides.
				// The unregister starts once the cycle passed its claim check
				// and runs alongside the cycle's puts.
				started := make(chan struct{})
				var once sync.Once
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					defer once.Do(func() { close(started) })
					_, _ = ingestClaimed(t, st, id, dir, func() { once.Do(func() { close(started) }) })
				}()
				go func() {
					defer wg.Done()
					<-started
					if err := st.DeleteLayerConfig(context.Background(), "t", id); err != nil {
						t.Errorf("DeleteLayerConfig: %v", err)
					}
				}()
				wg.Wait()
				if live := liveRowsOf(t, st, id); len(live) > 0 {
					leaks = append(leaks, fmt.Sprintf("%s:%d", id, len(live)))
				}
				if _, err := storetest.PurgeExpired(context.Background(), st, time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if len(leaks) > 0 {
				t.Errorf("unregistered layers holding live rows: %s", strings.Join(leaks, " "))
			}
		})
	}
}
