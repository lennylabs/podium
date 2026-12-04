package serverboot

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// r7RestoreDuringLookup restores the layer right after the register handler
// read it as unregistered: a restore that commits between the handler's
// read and its vector reset.
type r7RestoreDuringLookup struct {
	*store.Memory
	armed bool
}

func (s *r7RestoreDuringLookup) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	out, err := s.Memory.ListDeletedLayerConfigs(ctx, tenantID)
	if s.armed {
		s.armed = false
		_ = s.RestoreLayerConfig(ctx, tenantID, "board")
	}
	return out, err
}

// Spec: §8.4 — a registration writes over an unregistered ID only while the
// row is not live, and resets the vectors only after that write; a restore
// that commits first keeps its vectors. Before the fix the reset was decided
// on a read taken before it ran. A restore
// that lands in between leaves a live layer whose vectors the reset deletes.
func TestRegistration_RestoreBeforeTheWriteKeepsVectors(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemory()
	_ = mem.CreateTenant(ctx, store.Tenant{ID: "t"})
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "board", SourceType: "local", LocalPath: "/x/board", Public: true}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "board/a", Version: "1.0.0",
		ContentHash: "sha256:a", Type: "agent", Description: "d", Layer: "board"}); err != nil {
		t.Fatal(err)
	}
	vec := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	_ = vec.Put(ctx, "t", "board", "board/a", "1.0.0", v)
	if err := mem.DeleteLayerConfig(ctx, "t", "board"); err != nil {
		t.Fatal(err)
	}
	st := &r7RestoreDuringLookup{Memory: mem, armed: true}
	reset := registrationVectorReset(storeRetention{st: st, vec: vec})
	e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).WithLayerVectorReset(server.LayerVectorResetFunc(reset))
	ts := httptest.NewServer(e.Handler())
	defer ts.Close()
	registerOverHTTP(t, ts.URL, "board")
	if _, err := mem.GetManifest(ctx, "t", "board", "board/a", "1.0.0"); err != nil {
		t.Fatalf("control: the restored version is not served: %v", err)
	}
	got, _ := vec.Query(ctx, "t", v, 10, vector.Layers("board"))
	if len(got) == 0 {
		t.Errorf("board/a@1.0.0 is served by the restored layer but its vector was deleted by the registration's reset")
	}
}
