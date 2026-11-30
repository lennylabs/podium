package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// managedLike is the in-memory backend reporting layerless rows, as a managed
// backend does, and recording the keys it was asked to delete.
type managedLike struct {
	*vector.Memory
	deleted []string
	failDel bool
}

func (m *managedLike) HasRowsWithoutLayer(ctx context.Context, tenant string) (bool, error) {
	rows, err := m.RowsWithoutLayer(ctx, tenant)
	return len(rows) > 0, err
}

func (m *managedLike) Delete(ctx context.Context, tenant, layerID, id, version string) error {
	m.deleted = append(m.deleted, layerID+"|"+id+"@"+version)
	if m.failDel {
		return errors.New("index down")
	}
	return m.Memory.Delete(ctx, tenant, layerID, id, version)
}

// Spec: §4.7 — on a backend that reports vectors without a layer, a re-embed
// deletes the layerless vector under each artifact's and each DOMAIN.md
// path's key before it writes the row again, so no layerless vector of
// re-embedded content remains; a deletion that fails is reported as the
// artifact's failure.
func TestReembed_DeletesLayerlessKeysOnManagedBackends(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/x", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "quokka", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: "pub", Path: "pub",
		Raw: []byte("---\ndescription: quokka domain\n---\n")}); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	mem := vector.NewMemory(dim)
	_ = mem.Put(ctx, "t", "", "pub/x", "1.0.0", basis(dim, 1))
	_ = mem.Put(ctx, "t", "", "pub", core.LegacyDomainVectorVersion, basis(dim, 1))
	vec := &managedLike{Memory: mem}
	reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(vec, scriptedEmbedder{dim: dim})
	res, err := reg.Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("Reembed = %+v, %v", res, err)
	}
	if rows, _ := mem.RowsWithoutLayer(ctx, "t"); len(rows) != 0 {
		t.Errorf("layerless rows after the re-embed: %v", rows)
	}

	vec.failDel = true
	res, err = reg.Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 2 {
		t.Errorf("Reembed with a failing delete = %+v, %v; want both rows reported failed", res, err)
	}
}
