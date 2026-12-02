package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// racingUserStore stores bob's row at every version the admin layer's
// takeover places and refuses the takeover as the store refuses a put of a
// version another layer holds, as a user put that keeps committing after the
// takeover's last round does.
type racingUserStore struct{ store.Store }

func (s racingUserStore) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending, claim store.LayerClaim) ([]store.TakenRow, error) {
	if put == nil {
		return s.Store.TakeArtifact(ctx, tenantID, artifactID, put, pending, claim)
	}
	racing := *put
	racing.Layer, racing.ContentHash = "bob-notes", "sha256:bob"
	if err := s.PutManifest(ctx, racing); err != nil {
		return nil, err
	}
	return nil, store.ErrVersionHeldByOtherLayer
}

// Spec: §7.3.1 (A version another layer holds) — a conflict that another
// layer's concurrent ingest causes is answered with concurrent: true and a
// message that says the next ingest stores the artifact, and it does not
// direct the author to change the version.
func TestReingest_ConcurrentConflictMessage(t *testing.T) {
	st := lcStores(t)["sqlite"]
	f := lcSetup(t, st)
	dir := t.TempDir()
	rcWrite(t, dir, "ops/x", rcArtifact("agent", "1.0.0", "", ""))
	cfg := f.cfgs["org"]
	cfg.LocalPath = dir
	if err := st.PutLayerConfig(context.Background(), cfg); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	status, body := layerWritePost(t, newLayerWriteEndpoint(t, racingUserStore{st}, lcRoot), "/v1/layers/reingest?id=org", nil)
	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Conflicts []map[string]any `json:"conflicts"`
		} `json:"details"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if status != http.StatusConflict || env.Code != "ingest.immutable_violation" || len(env.Details.Conflicts) != 1 ||
		env.Details.Conflicts[0]["concurrent"] != true || strings.Contains(env.Message, "bump the version") ||
		!strings.Contains(env.Message, "next ingest") {
		t.Errorf("status %d body %s, want 409 with one concurrent conflict and a message naming the next ingest", status, body)
	}
}
