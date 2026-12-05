package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// recordingBeforeWrite is a store whose first visibility-conditional layer
// write is preceded by an ingest cycle that records ref, as a cycle that ends
// between an update's read and its write does.
type recordingBeforeWrite struct {
	*store.Memory
	ref  string
	done bool
}

func (s *recordingBeforeWrite) PutLayerConfigIf(ctx context.Context, cfg store.LayerConfig, expected store.VisibilityState) error {
	if !s.done {
		s.done = true
		if _, _, err := s.ClaimLayerIngest(ctx, cfg.TenantID, cfg.ID, "cycle"); err != nil {
			return err
		}
		at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
		if err := s.RecordLayerIngest(ctx, cfg.TenantID, cfg.ID, "cycle", s.ref, &at); err != nil {
			return err
		}
	}
	return s.Memory.PutLayerConfigIf(ctx, cfg, expected)
}

// Spec: §7.3.1 (Patch semantics on the update body, Removed artifacts) — an
// update that carries a visibility member and lands after a cycle recorded a
// newer reference keeps that reference in the store and answers the layer as
// stored, so its response does not name the reference the update read.
func TestLayerUpdate_VisibilityUpdateAnswersTheRecordedReference(t *testing.T) {
	t.Parallel()
	st := &recordingBeforeWrite{Memory: store.NewMemory(), ref: strings.Repeat("b", 40)}
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	seedLayer(t, st, store.LayerConfig{ID: "team", SourceType: "git", Repo: "https://github.com/acme/team.git", Ref: "main"})
	base := newLayerWriteServer(t, st, true, layer.Identity{Sub: "erin", IsAuthenticated: true}, nil)
	resp, body := mustPut(t, base, "/v1/layers/update?id=team", map[string]any{"public": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update = %d: %s", resp.StatusCode, body)
	}
	var out struct {
		Layer struct {
			LastIngestedRef string `json:"last_ingested_ref"`
			Public          bool   `json:"public"`
		} `json:"layer"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	stored, err := st.GetLayerConfig(context.Background(), "t", "team")
	if err != nil {
		t.Fatal(err)
	}
	if stored.LastIngestedRef != st.ref || out.Layer.LastIngestedRef != st.ref || !out.Layer.Public {
		t.Errorf("stored ref %q, answered %+v; want both %q and the layer public", stored.LastIngestedRef, out.Layer, st.ref)
	}
}

// failingReadBack is a store whose layer reads fail once a
// visibility-conditional layer write has committed.
type failingReadBack struct {
	*store.Memory
	wrote bool
}

func (s *failingReadBack) PutLayerConfigIf(ctx context.Context, cfg store.LayerConfig, expected store.VisibilityState) error {
	err := s.Memory.PutLayerConfigIf(ctx, cfg, expected)
	s.wrote = err == nil
	return err
}

func (s *failingReadBack) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	if s.wrote {
		return store.LayerConfig{}, context.DeadlineExceeded
	}
	return s.Memory.GetLayerConfig(ctx, tenantID, id)
}

// Spec: §7.3.1 (Patch semantics on the update body) — an update whose read
// back fails after its write committed answers the layer it wrote, derived
// from its read: a change of a git layer's ref answers an empty last ingested
// reference, as the write stored.
func TestLayerUpdate_VisibilityUpdateWithAFailedReadBack(t *testing.T) {
	t.Parallel()
	st := &failingReadBack{Memory: store.NewMemory()}
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	seedLayer(t, st.Memory, store.LayerConfig{ID: "team", SourceType: "git", Repo: "https://github.com/acme/team.git", Ref: "main", LastIngestedRef: strings.Repeat("a", 40)})
	base := newLayerWriteServer(t, st, true, layer.Identity{Sub: "erin", IsAuthenticated: true}, nil)
	resp, body := mustPut(t, base, "/v1/layers/update?id=team", map[string]any{"public": true, "ref": "release"})
	var out struct {
		Layer struct {
			Ref             string `json:"ref"`
			LastIngestedRef string `json:"last_ingested_ref"`
			Public          bool   `json:"public"`
		} `json:"layer"`
	}
	if err := json.Unmarshal(body, &out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("update = %d: %s", resp.StatusCode, body)
	}
	if out.Layer.Ref != "release" || out.Layer.LastIngestedRef != "" || !out.Layer.Public {
		t.Errorf("answered %+v, want ref release, no last ingested reference, and public", out.Layer)
	}
}
