package core_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.8 — the tenant-wide storage usage is reported only on the
// tenant-wide read an admin makes. Every other read counts the manifests the
// caller can see, so a version stored in a hidden layer moves the admin's
// figure and leaves a non-member's figure unchanged.
func TestQuota_StorageScopeFollowsCaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	ingestLayer := func(layerID string, files fstest.MapFS) {
		t.Helper()
		if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: layerID, Files: files}); err != nil {
			t.Fatalf("ingest %s: %v", layerID, err)
		}
	}
	art := func(desc string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("---\ntype: agent\nversion: 1.0.0\ndescription: " + desc + "\n---\n\nbody\n")}
	}
	ingestLayer("pub", fstest.MapFS{"welcome/ARTIFACT.md": art("public welcome")})
	reg := core.New(st, "t", []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "team", Precedence: 2, Visibility: layer.Visibility{Groups: []string{"team"}}},
	})
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	alice := layer.Identity{Sub: "alice", IsAuthenticated: true, Groups: []string{"team"}}
	read := func(id layer.Identity, tenantWide bool) *core.QuotaInfo {
		t.Helper()
		q, err := reg.Quota(ctx, id, tenantWide)
		if err != nil {
			t.Fatalf("Quota: %v", err)
		}
		return q
	}
	bob1, anon1, alice1, admin1 := read(bob, false), read(layer.Identity{}, false), read(alice, false), read(bob, true)

	ingestLayer("team", fstest.MapFS{"plan/ARTIFACT.md": art("acquisition plan")})
	bob2, anon2, alice2, admin2 := read(bob, false), read(layer.Identity{}, false), read(alice, false), read(bob, true)

	if bob2.StorageBytes != bob1.StorageBytes || anon2.StorageBytes != anon1.StorageBytes {
		t.Errorf("non-member usage moved with a hidden-layer ingest: bob %d -> %d, anonymous %d -> %d",
			bob1.StorageBytes, bob2.StorageBytes, anon1.StorageBytes, anon2.StorageBytes)
	}
	if alice2.StorageBytes <= alice1.StorageBytes {
		t.Errorf("member usage did not count the visible ingest: %d -> %d", alice1.StorageBytes, alice2.StorageBytes)
	}
	if admin2.StorageBytes <= admin1.StorageBytes || admin2.StorageBytes != alice2.StorageBytes {
		t.Errorf("tenant usage = %d -> %d, want it to grow to the full catalog %d", admin1.StorageBytes, admin2.StorageBytes, alice2.StorageBytes)
	}
	for name, q := range map[string]*core.QuotaInfo{"bob": bob2, "anonymous": anon2, "alice": alice2} {
		if q.Scope != core.QuotaScopeVisible {
			t.Errorf("%s scope = %q, want %q", name, q.Scope, core.QuotaScopeVisible)
		}
	}
	if admin2.Scope != core.QuotaScopeTenant {
		t.Errorf("tenant-wide scope = %q, want %q", admin2.Scope, core.QuotaScopeTenant)
	}
}

// quotaTenantFails fails the tenant read with a store error.
type quotaTenantFails struct{ store.Store }

func (quotaTenantFails) GetTenant(context.Context, string) (store.Tenant, error) {
	return store.Tenant{}, errors.New("connection refused")
}

// quotaListFails fails the manifest list.
type quotaListFails struct{ store.Store }

func (quotaListFails) ListManifests(context.Context, string) ([]store.ManifestRecord, error) {
	return nil, errors.New("dial tcp 10.0.0.5:5432: connection refused")
}

// Spec: §4.7.8 — a manifest list that fails refuses the quota read with
// ErrUnavailable on the visible-view and the tenant-wide read alike, and a
// tenant the store does not hold reads as ErrNotFound.
func TestQuota_StoreFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	reg := core.New(quotaListFails{mem}, "t", nil)
	for _, tenantWide := range []bool{false, true} {
		if _, err := reg.Quota(ctx, layer.Identity{}, tenantWide); !errors.Is(err, core.ErrUnavailable) {
			t.Errorf("tenantWide=%v: err = %v, want ErrUnavailable", tenantWide, err)
		}
	}
	if _, err := core.New(mem, "absent", nil).Quota(ctx, layer.Identity{}, true); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("absent tenant: err = %v, want ErrNotFound", err)
	}
	if _, err := core.New(quotaTenantFails{mem}, "t", nil).Quota(ctx, layer.Identity{}, false); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("a failed tenant read: err = %v, want ErrUnavailable", err)
	}
}
