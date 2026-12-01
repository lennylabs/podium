package core_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// managedLike is the in-memory backend seen as a managed backend: it records
// no model per row, deletes a layerless row by key only when the row records
// no layer, and records the keys it was asked to delete.
type managedLike struct {
	vector.Provider
	mem      *vector.Memory
	separate bool
	deleted  []string
	failDel  bool
}

func (m *managedLike) DeleteLayerless(ctx context.Context, tenant, id, version string) error {
	m.deleted = append(m.deleted, id+"@"+version)
	if m.failDel {
		return errors.New("index down")
	}
	rows, err := m.mem.RowsWithoutLayer(ctx, tenant)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.ArtifactID == id && r.Version == version {
			return m.mem.DeleteRows(ctx, tenant, []vector.RowKey{r})
		}
	}
	return nil
}

func (m *managedLike) LayerlessKeySeparate() bool { return m.separate }

// Spec: §4.7 — after a re-embed writes a row, it deletes the layerless row
// under the artifact's key only where that key is separate (Pinecone), and
// the layerless domain row under the path's key on every managed backend; a
// deletion that fails is reported as that row's failure.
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
		Raw: []byte("---\ndescription: quokka domain\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	const dim = 8
	for _, tc := range []struct {
		name       string
		separate   bool
		wantDelete []string
	}{
		{"id ignores the layer", false, []string{"pub@" + core.LegacyDomainVectorVersion}},
		{"separate legacy id", true, []string{"pub/x@1.0.0", "pub@" + core.LegacyDomainVectorVersion}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := vector.NewMemory(dim)
			_ = mem.Put(ctx, "t", "", "pub/x", "1.0.0", basis(dim, 1))
			_ = mem.Put(ctx, "t", "", "pub", core.LegacyDomainVectorVersion, basis(dim, 1))
			vec := &managedLike{Provider: mem, mem: mem, separate: tc.separate}
			reg := core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
				WithVectorSearch(vec, scriptedEmbedder{dim: dim})
			res, err := reg.Reembed(ctx, core.ReembedOptions{})
			if err != nil || len(res.Failed) != 0 {
				t.Fatalf("Reembed = %+v, %v", res, err)
			}
			if rows, _ := mem.RowsWithoutLayer(ctx, "t"); len(rows) != 0 {
				t.Errorf("layerless rows after the re-embed: %v", rows)
			}
			if !reflect.DeepEqual(vec.deleted, tc.wantDelete) {
				t.Errorf("layerless deletes = %v, want %v", vec.deleted, tc.wantDelete)
			}
			vec.failDel = true
			res, err = reg.Reembed(ctx, core.ReembedOptions{})
			if err != nil || len(res.Failed) != len(tc.wantDelete) {
				t.Errorf("Reembed with a failing delete = %+v, %v; want %d row(s) reported failed", res, err, len(tc.wantDelete))
			}
		})
	}
}
