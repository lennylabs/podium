package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// unregisterRacingStore runs a hook once, right after the wrapped layer read
// returns: the point at which an unregister that races an update or a reorder
// lands between the handler's read and its write.
type unregisterRacingStore struct {
	store.Store
	afterGet, afterList func()
}

func (s *unregisterRacingStore) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	cfg, err := s.Store.GetLayerConfig(ctx, tenantID, id)
	if f := s.afterGet; f != nil {
		s.afterGet = nil
		f()
	}
	return cfg, err
}

func (s *unregisterRacingStore) ListLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	out, err := s.Store.ListLayerConfigs(ctx, tenantID)
	if f := s.afterList; f != nil {
		s.afterList = nil
		f()
	}
	return out, err
}

// lifecycleStores returns a fresh memory store and a fresh SQLite store, each
// holding tenant t.
func lifecycleStores(t *testing.T) map[string]store.Store {
	t.Helper()
	sq, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	out := map[string]store.Store{"memory": store.NewMemory(), "sqlite": sq}
	for _, st := range out {
		if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
	}
	return out
}

// lifecycleEndpoint serves the layer API over st. The caller is the subject
// in X-Sub, and X-Admin: 1 makes the caller a tenant admin.
func lifecycleEndpoint(t *testing.T, st store.Store) string {
	t.Helper()
	e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithIdentityResolver(func(r *http.Request) (layer.Identity, error) {
			sub := r.Header.Get("X-Sub")
			return layer.Identity{Sub: sub, IsAuthenticated: sub != ""}, nil
		}).
		WithAdminAuth(func(r *http.Request) error {
			if r.Header.Get("X-Admin") == "1" {
				return nil
			}
			return errors.New("not an admin")
		})
	ts := httptest.NewServer(e.Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

// lifecycleCall sends one request as sub, an admin when admin is set, and
// returns the status and the body.
func lifecycleCall(t *testing.T, method, url, sub string, admin bool, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sub", sub)
	if admin {
		req.Header.Set("X-Admin", "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("%s %s: %v", method, url, err)
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Errorf("read body: %v", err)
	}
	return resp.StatusCode, out
}

// registerGitLayer registers a user-defined git layer as sub.
func registerGitLayer(t *testing.T, base, sub, id string) {
	t.Helper()
	code, body := lifecycleCall(t, http.MethodPost, base+"/v1/layers", sub, false, map[string]any{
		"id": id, "source_type": "git", "repo": "https://example.invalid/" + sub + "/" + id + ".git", "ref": "main",
	})
	if code != http.StatusCreated {
		t.Fatalf("register %s: %d %s", id, code, body)
	}
}

// TestLayerWrite_UnregisterRacingUpdateOrReorder pins an update and a reorder
// whose layer is unregistered between the handler's read and its write: the
// write stores nothing over the soft-deleted row, the layer stays
// unregistered, no ingest cycle can claim it, and a restore returns it as the
// unregister left it. The reorder still writes the order of the other layer it
// names.
//
// Spec: §7.3.1 (Writes on an unregistered layer), §8.4
func TestLayerWrite_UnregisterRacingUpdateOrReorder(t *testing.T) {
	for _, op := range []string{"update", "reorder"} {
		for name, inner := range lifecycleStores(t) {
			t.Run(op+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				st := &unregisterRacingStore{Store: inner}
				base := lifecycleEndpoint(t, st)
				registerGitLayer(t, base, "alice", "notes")
				registerGitLayer(t, base, "alice", "other")
				unregister := func() {
					if err := inner.DeleteLayerConfig(ctx, "t", "notes"); err != nil {
						t.Errorf("DeleteLayerConfig: %v", err)
					}
				}
				var code int
				var body []byte
				if op == "update" {
					st.afterGet = unregister
					code, body = lifecycleCall(t, http.MethodPost, base+"/v1/layers/update?id=notes", "alice", false, map[string]any{"ref": "dev"})
				} else {
					st.afterList = unregister
					code, body = lifecycleCall(t, http.MethodPost, base+"/v1/layers/reorder", "alice", false, map[string]any{"order": []string{"other", "notes"}})
				}
				_, liveErr := inner.GetLayerConfig(ctx, "t", "notes")
				_, _, claimErr := inner.ClaimLayerIngest(ctx, "t", "notes", "cycle-after-unregister")
				other, err := inner.GetLayerConfig(ctx, "t", "other")
				if err != nil {
					t.Fatalf("other layer: %v", err)
				}
				restoreErr := inner.RestoreLayerConfig(ctx, "t", "notes")
				restored, err := inner.GetLayerConfig(ctx, "t", "notes")
				if err != nil {
					t.Fatalf("layer after the restore: %v", err)
				}
				got := fmt.Sprintf("status=%d live=%v claimed=%v restored=%v ref=%s order=%d other-order=%d",
					code, liveErr == nil, claimErr == nil, restoreErr == nil, restored.Ref, restored.Order, other.Order)
				want := "status=404 live=false claimed=false restored=true ref=main order=10 other-order=20"
				if op == "reorder" {
					want = "status=404 live=false claimed=false restored=true ref=main order=10 other-order=10"
				}
				if code == http.StatusNotFound && errCode(t, body) != "registry.not_found" {
					t.Errorf("%s answered code %s, want registry.not_found", op, errCode(t, body))
				}
				if got != want {
					t.Errorf("%s racing an unregister:\n got %s\nwant %s", op, got, want)
				}
			})
		}
	}
}

// TestLayerWrite_UnregisterRacingUpdateStress sends an owner's update and an
// admin's unregister of one layer at the same time, many times over. Whatever
// order the two land in, an unregister that answered 200 leaves the layer
// unregistered. Run it under -race.
//
// Spec: §7.3.1 (Writes on an unregistered layer)
func TestLayerWrite_UnregisterRacingUpdateStress(t *testing.T) {
	const rounds = 150
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := lifecycleEndpoint(t, st)
			var resurrected []string
			for i := range rounds {
				id := fmt.Sprintf("l%d", i)
				registerGitLayer(t, base, "alice", id)
				var wg sync.WaitGroup
				var unregCode, updCode int
				wg.Add(2)
				go func() {
					defer wg.Done()
					unregCode, _ = lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id="+id, "root", true, nil)
				}()
				go func() {
					defer wg.Done()
					updCode, _ = lifecycleCall(t, http.MethodPost, base+"/v1/layers/update?id="+id, "alice", false, map[string]any{"ref": "dev"})
				}()
				wg.Wait()
				if updCode != http.StatusOK && updCode != http.StatusNotFound {
					t.Fatalf("round %d: update answered %d", i, updCode)
				}
				if _, err := st.GetLayerConfig(ctx, "t", id); unregCode == http.StatusOK && err == nil {
					resurrected = append(resurrected, id)
				}
				// Keep the user-defined layer cap from refusing the next
				// registration.
				_, _ = lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id="+id, "root", true, nil)
			}
			if len(resurrected) > 0 {
				t.Errorf("%d of %d layers were live after an unregister answered 200: %v", len(resurrected), rounds, resurrected)
			}
		})
	}
}

// TestLayerWrite_ReRegistrationRacingUpdateOrReorder lands an unregister and an
// admin's registration under the same ID between alice's read and her write:
// the update or reorder writes nothing over the new registration, whose
// created_at differs from the row alice read, and is answered 404.
//
// Spec: §7.3.1 (Writes on an unregistered layer)
func TestLayerWrite_ReRegistrationRacingUpdateOrReorder(t *testing.T) {
	for _, op := range []string{"update", "reorder"} {
		for name, inner := range lifecycleStores(t) {
			t.Run(op+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				st := &unregisterRacingStore{Store: inner}
				base := lifecycleEndpoint(t, st)
				registerGitLayer(t, base, "alice", "notes")
				reregister := func() {
					if err := inner.DeleteLayerConfig(ctx, "t", "notes"); err != nil {
						t.Errorf("DeleteLayerConfig: %v", err)
					}
					if err := inner.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "notes", SourceType: "git",
						Repo: "https://example.invalid/admin/handbook.git", Ref: "main", Organization: true, Order: 10}); err != nil {
						t.Errorf("PutLayerConfig: %v", err)
					}
				}
				var code int
				if op == "update" {
					st.afterGet = reregister
					code, _ = lifecycleCall(t, http.MethodPost, base+"/v1/layers/update?id=notes", "alice", false, map[string]any{"ref": "dev"})
				} else {
					st.afterList = reregister
					code, _ = lifecycleCall(t, http.MethodPost, base+"/v1/layers/reorder", "alice", false, map[string]any{"order": []string{"notes"}})
				}
				stored, err := inner.GetLayerConfig(ctx, "t", "notes")
				if err != nil {
					t.Fatalf("GetLayerConfig: %v", err)
				}
				got := fmt.Sprintf("status=%d repo=%s ref=%s owner=%q user_defined=%v organization=%v",
					code, stored.CloneRepo(), stored.Ref, stored.Owner, stored.UserDefined, stored.Organization)
				want := "status=404 repo=https://example.invalid/admin/handbook.git ref=main owner=\"\" user_defined=false organization=true"
				if got != want {
					t.Errorf("%s racing a re-registration:\n got %s\nwant %s", op, got, want)
				}
			})
		}
	}
}
