package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// The §4.6 class rule: an admin-defined layer takes a colliding ID from a
// user-defined layer, and a collision within one class is rejected as before.
// The fixture tenant holds two admin-defined layers, org (visible to every
// authenticated caller) and fin (visible to the finance group), and two
// user-defined layers, bob-notes and carol-notes. Every ingest runs over
// POST /v1/layers/reingest as the layer's owner or as the admin root.

var (
	lcRoot  = layer.Identity{Sub: "root@acme.com", IsAuthenticated: true}
	lcBob   = layer.Identity{Sub: "bob@acme.com", IsAuthenticated: true}
	lcCarol = layer.Identity{Sub: "carol@acme.com", IsAuthenticated: true}
	lcDave  = layer.Identity{Sub: "dave@acme.com", IsAuthenticated: true, Groups: []string{"finance"}}
)

// lcFixture is one tenant with the four layers and a directory per layer.
type lcFixture struct {
	st   store.Store
	dirs map[string]string
	cfgs map[string]store.LayerConfig
}

// lcStores returns a fresh memory store and a fresh SQLite store.
func lcStores(t *testing.T) map[string]store.Store {
	t.Helper()
	sq, err := store.OpenSQLite(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	return map[string]store.Store{"memory": store.NewMemory(), "sqlite": sq}
}

func lcSetup(t *testing.T, st store.Store) *lcFixture {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: lcRoot.Sub, OrgID: "t"}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	f := &lcFixture{st: st, dirs: map[string]string{}, cfgs: map[string]store.LayerConfig{}}
	for i, cfg := range []store.LayerConfig{
		{ID: "org", SourceType: "local", Organization: true},
		{ID: "fin", SourceType: "local", Groups: []string{"finance"}},
		// A user-defined layer names a git source so the §7.3.1 local-source
		// rule does not refuse its non-admin owner; the runner reads LocalPath.
		{ID: "bob-notes", SourceType: "git", Repo: "https://github.com/bob/notes.git",
			UserDefined: true, Owner: lcBob.Sub, Users: []string{lcBob.Sub}},
		{ID: "carol-notes", SourceType: "git", Repo: "https://github.com/carol/notes.git",
			UserDefined: true, Owner: lcCarol.Sub, Users: []string{lcCarol.Sub}},
	} {
		cfg.TenantID, cfg.Order, cfg.LocalPath = "t", i+1, t.TempDir()
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatalf("PutLayerConfig(%s): %v", cfg.ID, err)
		}
		f.dirs[cfg.ID], f.cfgs[cfg.ID] = cfg.LocalPath, cfg
	}
	return f
}

// lcResult is the part of a reingest response these tests read.
type lcResult struct {
	Accepted int        `json:"accepted"`
	Rejected []rcReject `json:"rejected"`
	Removed  []string   `json:"removed"`
}

// reingest replaces the layer's directory with tree and reingests it as
// caller, failing the test on any status other than 200.
func (f *lcFixture) reingest(t *testing.T, layerID string, caller layer.Identity, tree map[string]string) (lcResult, string) {
	t.Helper()
	dir := t.TempDir()
	for id, src := range tree {
		rcWrite(t, dir, id, src)
	}
	cfg := f.cfgs[layerID]
	cfg.LocalPath = dir
	if err := f.st.PutLayerConfig(context.Background(), cfg); err != nil {
		t.Fatalf("PutLayerConfig(%s): %v", layerID, err)
	}
	f.cfgs[layerID] = cfg
	status, body := layerWritePost(t, newLayerWriteEndpoint(t, f.st, caller), "/v1/layers/reingest?id="+layerID, nil)
	if status != http.StatusOK {
		t.Fatalf("reingest %s: status %d: %s", layerID, status, body)
	}
	var out lcResult
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out, string(body)
}

func (f *lcFixture) registry(t *testing.T) *core.Registry {
	t.Helper()
	reg, err := core.New(f.st, "t", nil).WithLayerRows(context.Background(), "t")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	return reg
}

// served returns "<layer> <version>" for the artifact id loads as caller, or
// "not found".
func lcServed(t *testing.T, reg *core.Registry, caller layer.Identity, id, version string) string {
	t.Helper()
	res, err := reg.LoadArtifact(context.Background(), caller, id, core.LoadArtifactOptions{Version: version})
	if errors.Is(err, core.ErrNotFound) {
		return "not found"
	}
	if err != nil {
		t.Fatalf("LoadArtifact(%s, %s): %v", caller.Sub, id, err)
	}
	return res.Layer + " " + res.Version
}

// lcRows renders the stored rows of id, soft-deleted ones included, as
// "<version> <layer>" in version order.
func lcRows(t *testing.T, st store.Store, id string) string {
	t.Helper()
	rows, err := st.ListManifestsIncludingDeleted(context.Background(), "t")
	if err != nil {
		t.Fatalf("ListManifestsIncludingDeleted: %v", err)
	}
	var out []string
	for _, r := range rows {
		if r.ArtifactID == id {
			out = append(out, r.Version+" "+r.Layer)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// Spec: §4.6 (Collisions) — a user-defined layer that ingested an ID first
// does not keep an admin-defined layer from publishing it. The admin-defined
// layer's cycle stores its version, the user-defined layer's rows of the ID
// are deleted at every version, every caller who sees the admin-defined
// layer is served its artifact, and the user-defined layer's next cycle
// reports the package as a collision without removing anything.
func TestLayerClass_AdminLayerTakesIDFromUserLayer(t *testing.T) {
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			f.reingest(t, "bob-notes", lcBob, map[string]string{"ops/runbook": rcArtifact("agent", "0.9.0", "", "")})
			f.reingest(t, "bob-notes", lcBob, map[string]string{"ops/runbook": rcArtifact("agent", "1.0.0", "", "")})

			res, body := f.reingest(t, "org", lcRoot, map[string]string{
				"ops/runbook": rcArtifact("agent", "1.0.0", "", "tags: [org]\n"),
			})
			if res.Accepted != 1 || len(res.Rejected) != 0 {
				t.Fatalf("org cycle = %s, want ops/runbook accepted", body)
			}
			if got, want := lcRows(t, st, "ops/runbook"), "1.0.0 org"; got != want {
				t.Errorf("stored rows = %q, want %q", got, want)
			}
			reg := f.registry(t)
			for _, c := range []layer.Identity{lcCarol, lcBob} {
				if got := lcServed(t, reg, c, "ops/runbook", ""); got != "org 1.0.0" {
					t.Errorf("%s served %q, want org 1.0.0", c.Sub, got)
				}
			}

			res, body = f.reingest(t, "bob-notes", lcBob, map[string]string{"ops/runbook": rcArtifact("agent", "1.0.0", "", "")})
			if len(res.Rejected) != 1 || res.Rejected[0].Code != "ingest.collision" || len(res.Removed) != 0 {
				t.Errorf("bob's next cycle = %s, want one ingest.collision and nothing removed", body)
			}
			if got, want := lcRows(t, st, "ops/runbook"), "1.0.0 org"; got != want {
				t.Errorf("stored rows after bob's cycle = %q, want %q", got, want)
			}
		})
	}
}

// Spec: §4.6 (Collisions), §4.7.6, §7.3.1 — the takeover frees the versions
// and the content hashes the user-defined layer held, so a copy of the admin
// package's exact bytes, at an authored version or at a registry-assigned
// one, does not keep the admin-defined layer from storing it.
func TestLayerClass_AdminLayerTakesCopiedBytes(t *testing.T) {
	skill := "---\nname: deploy\ndescription: Deploy the service.\n---\n\nSteps.\n"
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			tree := map[string]string{
				"ops/same":            rcArtifact("agent", "1.0.0", "", ""),
				"ops/deploy/SKILL.md": skill,
			}
			if res, body := f.reingest(t, "bob-notes", lcBob, tree); res.Accepted != 2 {
				t.Fatalf("bob's cycle = %s, want two accepted", body)
			}
			res, body := f.reingest(t, "org", lcRoot, tree)
			if res.Accepted != 2 || len(res.Rejected) != 0 {
				t.Fatalf("org cycle = %s, want both accepted", body)
			}
			if got, want := lcRows(t, st, "ops/same")+" | "+lcRows(t, st, "ops/deploy"), "1.0.0 org | 0.0.0-auto.0 org"; got != want {
				t.Errorf("stored rows = %q, want %q", got, want)
			}
		})
	}
}

// Spec: §4.6 (Collisions), §8.4 — the takeover deletes a soft-deleted row of
// the user-defined layer as well, so restoring the unregistered layer does not
// serve the ID again beside the admin-defined layer's artifact.
func TestLayerClass_TakeoverSurvivesRestore(t *testing.T) {
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := lcSetup(t, st)
			f.reingest(t, "bob-notes", lcBob, map[string]string{"ops/runbook": rcArtifact("agent", "2.0.0", "", "")})
			if err := st.DeleteLayerConfig(ctx, "t", "bob-notes"); err != nil {
				t.Fatalf("DeleteLayerConfig: %v", err)
			}
			if res, body := f.reingest(t, "org", lcRoot, map[string]string{"ops/runbook": rcArtifact("agent", "1.0.0", "", "")}); res.Accepted != 1 {
				t.Fatalf("org cycle = %s, want accepted", body)
			}
			if err := st.RestoreLayerConfig(ctx, "t", "bob-notes"); err != nil {
				t.Fatalf("RestoreLayerConfig: %v", err)
			}
			if got, want := lcRows(t, st, "ops/runbook"), "1.0.0 org"; got != want {
				t.Errorf("stored rows after the restore = %q, want %q", got, want)
			}
			if got := lcServed(t, f.registry(t), lcBob, "ops/runbook", "2.0.0"); got != "not found" {
				t.Errorf("bob served %q at 2.0.0, want not found", got)
			}
		})
	}
}

// Spec: §4.6 (Collisions) — the owner of a user-defined layer from which an
// admin-defined layer the owner does not see took an ID sees no artifact of
// that ID, and a caller who sees that layer is served its artifact.
func TestLayerClass_TakeoverByHiddenAdminLayer(t *testing.T) {
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			f.reingest(t, "bob-notes", lcBob, map[string]string{"fin/plan": rcArtifact("agent", "1.0.0", "", "")})
			if res, body := f.reingest(t, "fin", lcRoot, map[string]string{"fin/plan": rcArtifact("agent", "1.0.0", "", "tags: [fin]\n")}); res.Accepted != 1 {
				t.Fatalf("fin cycle = %s, want accepted", body)
			}
			reg := f.registry(t)
			if got := lcServed(t, reg, lcBob, "fin/plan", ""); got != "not found" {
				t.Errorf("bob served %q, want not found", got)
			}
			if got := lcServed(t, reg, lcDave, "fin/plan", ""); got != "fin 1.0.0" {
				t.Errorf("dave served %q, want fin 1.0.0", got)
			}
		})
	}
}

// Spec: §4.6 (Collisions, Rejection) — the rejection a user-defined layer's
// cycle reports is the same whether the other copy is in an admin-defined
// layer the owner sees, in one the owner does not see, or in another user's
// layer, and the response names none of those layers. A collision within one
// class is still rejected and leaves the first copy in place.
func TestLayerClass_RejectionReadsTheSame(t *testing.T) {
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			f.reingest(t, "org", lcRoot, map[string]string{"a/visible": rcArtifact("agent", "1.0.0", "", "")})
			f.reingest(t, "fin", lcRoot, map[string]string{"b/hidden": rcArtifact("agent", "1.0.0", "", "")})
			f.reingest(t, "carol-notes", lcCarol, map[string]string{"c/user": rcArtifact("agent", "1.0.0", "", "")})

			res, body := f.reingest(t, "bob-notes", lcBob, map[string]string{
				"a/visible": rcArtifact("agent", "2.0.0", "", ""),
				"b/hidden":  rcArtifact("agent", "2.0.0", "", ""),
				"c/user":    rcArtifact("agent", "2.0.0", "", ""),
			})
			if len(res.Rejected) != 3 {
				t.Fatalf("bob's cycle = %s, want three rejections", body)
			}
			for _, r := range res.Rejected {
				want := rcReject{ArtifactID: r.ArtifactID, Code: "ingest.collision", Reason: layer.Collision{ArtifactID: r.ArtifactID}.Reason()}
				if r.Code != want.Code || r.Reason != want.Reason || r.Details != nil {
					t.Errorf("rejection = %+v, want %+v", r, want)
				}
			}
			for _, l := range []string{"org", "fin", "carol-notes"} {
				if strings.Contains(body, `"`+l+`"`) {
					t.Errorf("bob's response names layer %q: %s", l, body)
				}
			}

			// Within one class the first copy stays.
			if res, body := f.reingest(t, "org", lcRoot, map[string]string{"b/hidden": rcArtifact("agent", "3.0.0", "", "")}); len(res.Rejected) != 1 || res.Rejected[0].Code != "ingest.collision" {
				t.Errorf("org cycle over fin's ID = %s, want ingest.collision", body)
			}
			if got, want := lcRows(t, st, "b/hidden")+" | "+lcRows(t, st, "c/user"), "1.0.0 fin | 1.0.0 carol-notes"; got != want {
				t.Errorf("stored rows = %q, want %q", got, want)
			}
		})
	}
}
