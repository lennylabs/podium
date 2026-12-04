package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Same-ID copies at ingest (§4.6): every layer stores an artifact whose ID or
// version another layer holds as its own copy, and no reingest answer
// depends on another layer's rows. The fixture tenant holds two admin-defined
// layers, org (visible to every authenticated caller) and fin (visible to the
// finance group), and two user-defined layers, bob-notes and carol-notes.
// Every ingest runs over POST /v1/layers/reingest as the layer's owner or as
// the admin root.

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
	// clock is the reingest endpoint's clock; nil is the wall clock.
	clock clock.Clock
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
	Accepted   int        `json:"accepted"`
	Idempotent int        `json:"idempotent"`
	Rejected   []rcReject `json:"rejected"`
	Removed    []string   `json:"removed"`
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
	status, body := layerWritePost(t, newLayerWriteEndpointAt(t, f.st, caller, f.clock), "/v1/layers/reingest?id="+layerID, nil)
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

// Spec: §4.6 (Same-ID copies), §7.3.1 (Rows of other layers) — a
// user-defined layer that ingested an ID first and an admin-defined layer
// that ingests it later at the same version with other bytes each store a
// copy. The owner of the user-defined layer is served its own copy, every
// other caller who sees the admin-defined layer is served that layer's copy,
// and the owner's next cycle finds its copy unchanged and removes nothing.
func TestLayerCopies_UserAndAdminLayersEachKeepACopy(t *testing.T) {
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
			if got, want := lcRows(t, st, "ops/runbook"), "0.9.0 bob-notes, 1.0.0 bob-notes, 1.0.0 org"; got != want {
				t.Errorf("stored rows = %q, want %q", got, want)
			}
			reg := f.registry(t)
			for _, c := range []struct {
				who  layer.Identity
				want string
			}{{lcCarol, "org 1.0.0"}, {lcBob, "bob-notes 1.0.0"}, {lcDave, "org 1.0.0"}} {
				if got := lcServed(t, reg, c.who, "ops/runbook", ""); got != c.want {
					t.Errorf("%s served %q, want %q", c.who.Sub, got, c.want)
				}
			}

			res, body = f.reingest(t, "bob-notes", lcBob, map[string]string{"ops/runbook": rcArtifact("agent", "1.0.0", "", "")})
			if len(res.Rejected) != 0 || res.Idempotent != 1 || len(res.Removed) != 0 {
				t.Errorf("bob's next cycle = %s, want ops/runbook unchanged and nothing removed", body)
			}
		})
	}
}

// Spec: §4.6 (Same-ID copies), §4.7.6, §7.3.1 — the content-hash uniqueness
// of registry-assigned versions applies per copy: a copy of another layer's
// exact bytes, at an authored version or at a registry-assigned one, is
// stored in each layer, and each layer's skill takes the first
// registry-assigned version of its own rows.
func TestLayerCopies_SameBytesInTwoLayers(t *testing.T) {
	skill := "---\nname: deploy\ndescription: Deploy the service.\n---\n\nSteps.\n"
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			tree := map[string]string{"ops/deploy/SKILL.md": skill, "ops/runbook": rcArtifact("agent", "1.0.0", "", "")}
			for _, l := range []struct {
				id     string
				caller layer.Identity
			}{{"bob-notes", lcBob}, {"org", lcRoot}, {"fin", lcRoot}} {
				if res, body := f.reingest(t, l.id, l.caller, tree); res.Accepted != 2 || len(res.Rejected) != 0 {
					t.Errorf("%s cycle = %s, want both artifacts accepted", l.id, body)
				}
			}
			want := "0.0.0-auto.0 bob-notes, 0.0.0-auto.0 fin, 0.0.0-auto.0 org | 1.0.0 bob-notes, 1.0.0 fin, 1.0.0 org"
			if got := lcRows(t, st, "ops/deploy") + " | " + lcRows(t, st, "ops/runbook"); got != want {
				t.Errorf("stored rows = %q, want %q", got, want)
			}
		})
	}
}

// Spec: §4.6 (Same-ID copies), §8.4 — an unregistered layer's copy is served
// by no read, and a restore of the layer serves it again beside the copy
// another layer stored meanwhile: its owner is served it, and other callers
// keep the admin-defined copy.
func TestLayerCopies_RestoredLayerServesItsCopyAgain(t *testing.T) {
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			ctx := context.Background()
			f.reingest(t, "bob-notes", lcBob, map[string]string{"ops/runbook": rcArtifact("agent", "1.0.0", "", "")})
			if err := st.DeleteLayerConfig(ctx, "t", "bob-notes"); err != nil {
				t.Fatalf("DeleteLayerConfig: %v", err)
			}
			if res, body := f.reingest(t, "org", lcRoot, map[string]string{"ops/runbook": rcArtifact("agent", "1.0.0", "", "tags: [org]\n")}); res.Accepted != 1 {
				t.Fatalf("org cycle = %s, want ops/runbook accepted", body)
			}
			before := lcServed(t, f.registry(t), lcBob, "ops/runbook", "")
			if err := st.RestoreLayerConfig(ctx, "t", "bob-notes"); err != nil {
				t.Fatalf("RestoreLayerConfig: %v", err)
			}
			reg := f.registry(t)
			got := before + " | " + lcServed(t, reg, lcBob, "ops/runbook", "") + " | " + lcServed(t, reg, lcCarol, "ops/runbook", "")
			if want := "org 1.0.0 | bob-notes 1.0.0 | org 1.0.0"; got != want {
				t.Errorf("served = %q, want %q", got, want)
			}
		})
	}
}

// Spec: §4.6 (What a caller learns about other layers), §7.3.1 (Rows of other
// layers) — the ingest half of the oracle tests over HTTP: bob's reingest
// response is byte-identical whether no other layer holds his IDs or another
// copy of each is in an admin-defined layer he sees, in one he does not see,
// served, soft-deleted, or at his own version, or in another user's layer,
// and it names none of those layers. The two runs answer at instants on
// either side of a second boundary, so the comparison holds whenever a run
// answers, and each answer's queued_at is checked against its own clock.
func TestLayerCopies_ReingestAnswerReadsTheSame(t *testing.T) {
	bobTree := map[string]string{
		"a/visible": rcArtifact("agent", "1.0.0", "", ""),
		"b/hidden":  rcArtifact("agent", "1.0.0", "", "deprecated: true\n"),
		"c/user":    rcArtifact("agent", "1.0.0", "", ""),
		"d/removed": rcArtifact("agent", "1.0.0", "", ""),
	}
	answer := func(t *testing.T, st store.Store, others bool, at time.Time) string {
		f := lcSetup(t, st)
		f.clock = clock.NewFrozen(at)
		if others {
			f.reingest(t, "org", lcRoot, map[string]string{"a/visible": rcArtifact("agent", "1.0.0", "", "tags: [org]\n")})
			f.reingest(t, "fin", lcRoot, map[string]string{"b/hidden": rcArtifact("agent", "2.0.0", "", ""), "d/removed": rcArtifact("agent", "1.0.0", "", "tags: [fin]\n")})
			f.reingest(t, "fin", lcRoot, map[string]string{"b/hidden": rcArtifact("agent", "2.0.0", "", "")})
			f.reingest(t, "carol-notes", lcCarol, map[string]string{"c/user": rcArtifact("agent", "1.0.0", "", "")})
		}
		_, body := f.reingest(t, "bob-notes", lcBob, bobTree)
		for _, l := range []string{"org", "fin", "carol-notes"} {
			if strings.Contains(body, `"`+l+`"`) {
				t.Errorf("bob's response names layer %q: %s", l, body)
			}
		}
		return lcScrubQueuedAt(t, lcScrubTrace(body), at)
	}
	before := time.Date(2026, 12, 2, 10, 0, 0, 900_000_000, time.UTC)
	after := before.Add(200 * time.Millisecond)
	for name := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			without := answer(t, lcStores(t)[name], false, before)
			with := answer(t, lcStores(t)[name], true, after)
			if without != with {
				t.Errorf("another layer's rows changed bob's answer:\n--- without\n%s\n--- with\n%s", without, with)
			}
			if !strings.Contains(without, `"accepted":4`) {
				t.Errorf("bob's cycle accepted less than his four artifacts: %s", without)
			}
		})
	}
}

// lcScrubQueuedAt checks that the answer's queued_at is the endpoint clock's
// instant in RFC 3339 form and removes it, so a comparison of two answers
// does not depend on when each run answered.
func lcScrubQueuedAt(t *testing.T, body string, at time.Time) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if got, want := m["queued_at"], at.UTC().Format(time.RFC3339); got != want {
		t.Errorf("queued_at = %v, want %q", got, want)
	}
	delete(m, "queued_at")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(out)
}

// lcScrubTrace removes the response members that differ between two runs
// whatever their stores hold: the trace ID.
func lcScrubTrace(body string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return body
	}
	delete(m, "trace_id")
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return string(out)
}

// Spec: §4.6 (Same-ID copies), §7.3.1 (Rows of other layers) — reingests of
// three layers that store one (artifact_id, version) with different bytes at
// the same time each answer 200 with the artifact accepted, and each layer
// holds its own copy, on every store. Run with -race.
func TestLayerCopies_RacingReingestsEachStoreACopy(t *testing.T) {
	for _, factory := range ingestConvergenceStores(t) {
		t.Run(factory.name, func(t *testing.T) {
			st := factory.open(t)
			f := lcSetup(t, st)
			callers := map[string]layer.Identity{"org": lcRoot, "fin": lcRoot, "bob-notes": lcBob}
			for id := range callers {
				dir := t.TempDir()
				rcWrite(t, dir, "ops/race", rcArtifact("agent", "1.0.0", "", "tags: ["+strings.ReplaceAll(id, "-", "")+"]\n"))
				cfg := f.cfgs[id]
				cfg.LocalPath = dir
				if err := st.PutLayerConfig(context.Background(), cfg); err != nil {
					t.Fatalf("PutLayerConfig: %v", err)
				}
			}
			answers := make(chan string, len(callers))
			var wg sync.WaitGroup
			for id, caller := range callers {
				base := newLayerWriteEndpoint(t, st, caller)
				wg.Add(1)
				go func() {
					defer wg.Done()
					status, body := layerWritePost(t, base, "/v1/layers/reingest?id="+id, nil)
					var res lcResult
					_ = json.Unmarshal(body, &res)
					if status != http.StatusOK || res.Accepted != 1 || len(res.Rejected) != 0 {
						answers <- fmt.Sprintf("%s: %d %s", id, status, body)
					}
				}()
			}
			wg.Wait()
			close(answers)
			for a := range answers {
				t.Errorf("racing reingest: %s", a)
			}
			if got, want := lcRows(t, st, "ops/race"), "1.0.0 bob-notes, 1.0.0 fin, 1.0.0 org"; got != want {
				t.Errorf("stored rows = %q, want %q", got, want)
			}
		})
	}
}
