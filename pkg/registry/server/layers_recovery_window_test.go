package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §8.4 — an unregistered layer is restorable, and listed as
// restorable, only within its recovery window. A restore past the window is
// refused with registry.not_found because the retention sweep can already
// have deleted the layer's vectors. Before the fix any tombstoned layer was
// restorable, so a layer whose vectors a sweep had deleted came back with
// none.
// Matrix: §6.10 (registry.not_found)
func TestRestore_RefusesLayerPastRecoveryWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old", "recent"} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "git", Repo: "https://example.invalid/" + id}); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteLayerConfig(ctx, "t", id); err != nil {
			t.Fatal(err)
		}
	}
	// Both layers are unregistered now; the endpoint's clock moves.
	now := time.Now().UTC().Add(30 * 24 * time.Hour)
	e := NewLayerEndpoint(st, "t", NewModeTracker()).WithRecoveryWindow(30*24*time.Hour, func() time.Time { return now })

	rec := httptest.NewRecorder()
	e.list(rec, httptest.NewRequest(http.MethodGet, "/v1/layers?deleted=true", nil))
	var listed struct {
		Layers []LayerObject `json:"layers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v (%s)", err, rec.Body.String())
	}
	if len(listed.Layers) != 0 {
		t.Errorf("restorable layers at day 30 = %+v, want none (both windows ended)", listed.Layers)
	}

	now = time.Now().UTC().Add(time.Hour)
	rec = httptest.NewRecorder()
	e.list(rec, httptest.NewRequest(http.MethodGet, "/v1/layers?deleted=true", nil))
	listed.Layers = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &listed)
	if len(listed.Layers) != 2 {
		t.Errorf("restorable layers within the window = %+v, want both", listed.Layers)
	}

	now = time.Now().UTC().Add(31 * 24 * time.Hour)
	rec = httptest.NewRecorder()
	e.restore(rec, httptest.NewRequest(http.MethodPost, "/v1/layers/restore?id=old", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("restore past the window: status %d (%s), want 404", rec.Code, rec.Body.String())
	}
	if env := decodeEnvelope(t, rec); env.Code != "registry.not_found" {
		t.Errorf("code = %q, want registry.not_found", env.Code)
	}
	if _, err := st.GetLayerConfig(ctx, "t", "old"); err == nil {
		t.Errorf("a refused restore restored the layer")
	}

	now = time.Now().UTC()
	rec = httptest.NewRecorder()
	e.restore(rec, httptest.NewRequest(http.MethodPost, "/v1/layers/restore?id=recent", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("restore within the window: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
}

// Spec: §8.4 — with no window configured, every unregistered layer stays
// restorable, and the wall clock is the default.
func TestRecoveryWindow_Unbounded(t *testing.T) {
	t.Parallel()
	gone := time.Now().Add(-365 * 24 * time.Hour)
	if !(recoveryWindow{}).recoverable(store.LayerConfig{DeletedAt: &gone}) {
		t.Errorf("the zero window refused a restore")
	}
	e := NewLayerEndpoint(store.NewMemory(), "t", NewModeTracker()).WithRecoveryWindow(time.Hour, nil)
	if e.recovery.recoverable(store.LayerConfig{DeletedAt: &gone}) {
		t.Errorf("a one-hour window admitted a layer unregistered a year ago")
	}
}
