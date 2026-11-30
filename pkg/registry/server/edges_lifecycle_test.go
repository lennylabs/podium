package server_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestIngest_DependencyEdgesFollowTheLayer ingests an agent that delegates to
// another artifact and walks its layer through unregister, restore, and
// purge: dependents_of stops reading the edge at the unregister, reads it
// again after the restore, and no longer holds it after the purge, also once
// another principal registers the ID.
//
// Spec: §8.4, §4.7.3
func TestIngest_DependencyEdgesFollowTheLayer(t *testing.T) {
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := lifecycleEndpoint(t, st)
			registerGitLayer(t, base, "alice", "notes")
			dir := t.TempDir()
			pkg := filepath.Join(dir, "plans", "router")
			if err := os.MkdirAll(pkg, 0o755); err != nil {
				t.Fatal(err)
			}
			agent := "---\ntype: agent\nversion: 1.0.0\ndescription: Routes the quarterly acquisition plan requests.\ndelegates_to:\n  - finance/target\n---\n\nRoutes.\n"
			if err := os.WriteFile(filepath.Join(pkg, "ARTIFACT.md"), []byte(agent), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
				t.Fatalf("ingest: %v", err)
			}
			var got []string
			edges := func(step string) {
				deps, err := st.DependentsOf(ctx, "t", "finance/target")
				if err != nil {
					t.Fatal(err)
				}
				deg, err := st.DependencyInDegree(ctx, "t")
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%s=%d/%d", step, len(deps), deg["finance/target"]))
			}
			edges("ingested")
			if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
				t.Fatalf("unregister: %d %s", code, body)
			}
			edges("unregistered")
			if err := st.RestoreLayerConfig(ctx, "t", "notes"); err != nil {
				t.Fatal(err)
			}
			edges("restored")
			if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
				t.Fatalf("unregister: %d %s", code, body)
			}
			if _, err := st.PurgeExpiredLayerDeletions(ctx, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			registerGitLayer(t, base, "bob", "notes")
			edges("purged")
			if s, want := fmt.Sprint(got), "[ingested=1/1 unregistered=0/0 restored=1/1 purged=0/0]"; s != want {
				t.Errorf("dependency edges across the layer lifecycle: %s, want %s", s, want)
			}
		})
	}
}
