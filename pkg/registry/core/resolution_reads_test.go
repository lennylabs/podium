package core_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// benchRegistry stores layers user-defined layers, each owned by its own
// user, with perLayer artifacts of one version each, and one admin-defined
// layer that holds the loaded ID, over the store open returns.
func benchRegistry(b *testing.B, st store.Store, layers, perLayer int) *core.Registry {
	b.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		b.Fatal(err)
	}
	put := func(layerID, id string) {
		m := store.ManifestRecord{TenantID: resTenant, ArtifactID: id, Version: "1.0.0", Layer: layerID, Type: "agent",
			Description: "Bench.", IngestedAt: resBase,
			Frontmatter: []byte("---\ntype: agent\nversion: 1.0.0\ndescription: Bench.\n---\n\n" + layerID + "\n")}
		m.ContentHash = "sha256:" + version.CanonicalContentHash(m.Frontmatter, nil, nil)
		if err := st.PutManifest(ctx, m); err != nil {
			b.Fatal(err)
		}
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: resTenant, ID: "org", SourceType: "local", Order: 1, Organization: true}); err != nil {
		b.Fatal(err)
	}
	put("org", resID)
	for l := 0; l < layers; l++ {
		id := fmt.Sprintf("user-%03d", l)
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: resTenant, ID: id, SourceType: "local", Order: 1,
			UserDefined: true, Owner: id, Users: []string{id}}); err != nil {
			b.Fatal(err)
		}
		for a := 0; a < perLayer; a++ {
			put(id, fmt.Sprintf("%s/notes/a%04d", id, a))
		}
	}
	reg, err := core.New(st, resTenant, nil).WithLayerRows(ctx, resTenant)
	if err != nil {
		b.Fatal(err)
	}
	return reg
}

// BenchmarkLoadArtifact_TenantRows measures one load_artifact by a caller who
// sees one layer, as the tenant's other layers grow: the cost of resolution
// as a function of the rows the caller cannot see.
func BenchmarkLoadArtifact_TenantRows(b *testing.B) {
	caller := layer.Identity{Sub: "carol", IsAuthenticated: true}
	for _, backend := range []string{"memory", "sqlite"} {
		for _, size := range []struct{ layers, perLayer int }{{10, 10}, {100, 100}, {200, 250}} {
			b.Run(fmt.Sprintf("%s/layers=%d/rows=%d", backend, size.layers, size.layers*size.perLayer), func(b *testing.B) {
				var st store.Store = store.NewMemory()
				if backend == "sqlite" {
					s, err := store.OpenSQLite(filepath.Join(b.TempDir(), "bench.db"))
					if err != nil {
						b.Fatal(err)
					}
					b.Cleanup(func() { _ = s.Close() })
					st = s
				}
				reg := benchRegistry(b, st, size.layers, size.perLayer)
				ctx := context.Background()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if _, err := reg.LoadArtifact(ctx, caller, resID, core.LoadArtifactOptions{}); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// readCountingStore records the manifest listings a read makes, and fails
// ListManifestsInLayers with failIn when it is set.
type readCountingStore struct {
	*store.Memory
	full   int
	ranges [][]string
	failIn error
}

func (s *readCountingStore) ListManifests(ctx context.Context, tenantID string) ([]store.ManifestRecord, error) {
	s.full++
	return s.Memory.ListManifests(ctx, tenantID)
}

func (s *readCountingStore) ListManifestsInLayers(ctx context.Context, tenantID string, layerIDs []string, artifactID string) ([]store.ManifestRecord, error) {
	s.ranges = append(s.ranges, append([]string{artifactID}, layerIDs...))
	if s.failIn != nil {
		return nil, s.failIn
	}
	return s.Memory.ListManifestsInLayers(ctx, tenantID, layerIDs, artifactID)
}

// Spec: §4.6 (Resolution order, Same-ID copies), §13.4 (Key migrations) — a
// load that names no layer reads the loaded ID's rows of the caller's visible
// layers alone, through the per-layer key ranges, and lists no row of the
// tenant's other IDs or of a layer the caller cannot see; its answer is the
// answer of the full view, and a store failure of that read answers
// registry.unavailable. A public-mode caller, whose view bypasses layer
// filtering, still reads the whole view.
func TestLoadArtifact_ReadsTheVisibleLayersOfTheID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &readCountingStore{Memory: store.NewMemory()}
	if err := st.CreateTenant(ctx, store.Tenant{ID: resTenant}); err != nil {
		t.Fatal(err)
	}
	resLayer(t, st, store.LayerConfig{ID: "org-defaults", Order: 1, Organization: true})
	resLayer(t, st, store.LayerConfig{ID: "team-finance", Order: 2, Groups: []string{resFinance}})
	resLayer(t, st, store.LayerConfig{ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob"})
	resRow(t, st, "org-defaults", resID, "1.0.0", 0)
	resRow(t, st, "team-finance", resID, "1.2.0", 1)
	resRow(t, st, "bob-personal", resID, "1.4.0", 2)
	reg, err := core.New(st, resTenant, nil).WithLayerRows(ctx, resTenant)
	if err != nil {
		t.Fatal(err)
	}
	for caller, want := range map[string]string{"alice": "team-finance 1.2.0 [org-defaults]", "carol": "org-defaults 1.0.0 []"} {
		st.full, st.ranges = 0, nil
		if got := resServed(t, reg, caller, core.LoadArtifactOptions{}); got != want {
			t.Errorf("%s served %q, want %q", caller, got, want)
		}
		if st.full != 0 || len(st.ranges) != 1 || st.ranges[0][0] != resID {
			t.Errorf("%s: %d full listings, ranges %v", caller, st.full, st.ranges)
			continue
		}
		for _, l := range st.ranges[0][1:] {
			if l == "bob-personal" {
				t.Errorf("%s's load read the hidden layer bob-personal: %v", caller, st.ranges)
			}
		}
	}
	st.full, st.ranges = 0, nil
	if _, err := reg.LoadArtifact(ctx, resCallers["anon"], resID, core.LoadArtifactOptions{}); err != nil || st.full != 1 {
		t.Errorf("public-mode load = %v with %d full listings, want the whole view read once", err, st.full)
	}
	st.failIn = fmt.Errorf("disk gone")
	if _, err := reg.LoadArtifact(ctx, resCallers["alice"], resID, core.LoadArtifactOptions{}); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("load over a failing read = %v, want ErrUnavailable", err)
	}
}
