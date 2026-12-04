package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// layerReadFails fails the key-range read a layer-qualified load makes.
type layerReadFails struct {
	store.Store
}

func (layerReadFails) ListManifestsInLayers(context.Context, string, []string, string) ([]store.ManifestRecord, error) {
	return nil, errors.New("simulated db outage")
}

// lqRegistry returns a registry over a store that keeps no layer rows and
// holds one row of team/x in each of the layers a and b.
func lqRegistry(t *testing.T, wrap func(store.Store) store.Store) *core.Registry {
	t.Helper()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ layerID, ver string }{{"a", "1.0.0"}, {"b", "2.0.0"}} {
		rec := storetest.Seal(t, store.ManifestRecord{
			TenantID: "t", ArtifactID: "team/x", Version: row.ver, Type: "agent", Layer: row.layerID,
			Frontmatter: []byte("---\ntype: agent\ndescription: " + row.layerID + "\n---\n"),
		}, nil, nil)
		if err := st.PutManifest(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	return core.New(wrap(st), "t", nil)
}

// Spec: §4.6 (Layer-qualified reads, Public-mode bypass), §4.7.2 — in a view
// that admits every layer, a qualified load reads the named layer's copy and
// answers a layer that holds no row as a missing ID; a non-admin caller that
// asks for the diagnostic override is refused before any row is read; and a
// failed key-range read is registry.unavailable.
func TestLoadArtifact_LayerQualifiedBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := lqRegistry(t, func(s store.Store) store.Store { return s })
	for _, id := range []layer.Identity{{IsPublic: true}, {Sub: "carol", IsAuthenticated: true}} {
		res, err := plain.LoadArtifact(ctx, id, "team/x", core.LoadArtifactOptions{Layer: "a"})
		if err != nil || res.Version != "1.0.0" || res.Layer != "a" {
			t.Errorf("%+v layer a = %+v, %v; want 1.0.0 from a", id, res, err)
		}
		if _, err := plain.LoadArtifact(ctx, id, "team/x", core.LoadArtifactOptions{Layer: "none"}); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%+v layer none: err = %v, want ErrNotFound", id, err)
		}
	}
	carol := layer.Identity{Sub: "carol", IsAuthenticated: true}
	if _, err := plain.LoadArtifact(ctx, carol, "team/x", core.LoadArtifactOptions{Layer: "b", AsAdmin: true}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("non-admin override: err = %v, want ErrForbidden", err)
	}
	failing := lqRegistry(t, func(s store.Store) store.Store { return layerReadFails{s} })
	if _, err := failing.LoadArtifact(ctx, carol, "team/x", core.LoadArtifactOptions{Layer: "b"}); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("failed layer read: err = %v, want ErrUnavailable", err)
	}
}

// listFails fails the tenant listing that an admin override read makes.
type listFails struct {
	store.Store
}

func (listFails) ListManifests(context.Context, string) ([]store.ManifestRecord, error) {
	return nil, errors.New("simulated db outage")
}

// Spec: §4.7.2, §13.12 — a failed listing under the admin override is
// registry.unavailable for a load and owns no object for the /objects/ route,
// which fails closed.
func TestAdminOverride_ListingFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	erin := layer.Identity{Sub: "erin", IsAuthenticated: true}
	reg := lqRegistry(t, func(s store.Store) store.Store {
		if err := s.GrantAdmin(ctx, store.AdminGrant{UserID: "erin", OrgID: "t"}); err != nil {
			t.Fatal(err)
		}
		return listFails{s}
	})
	if _, err := reg.LoadArtifact(ctx, erin, "team/x", core.LoadArtifactOptions{AsAdmin: true}); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("admin load over a failed listing: err = %v, want ErrUnavailable", err)
	}
	if _, ok := reg.ResolveResourceOwner(ctx, erin, "deadbeef", true); ok {
		t.Error("admin object check over a failed listing owned the key")
	}
}
