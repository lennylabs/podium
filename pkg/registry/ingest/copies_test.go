package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// The copies tests use one tenant with two admin-defined layers, org and
// fin, and bob's user-defined layer bob-notes. fin is the layer bob cannot
// see.

func tkArtifact(version, desc, extra string) string {
	return "---\ntype: agent\nversion: " + version + "\ndescription: " + desc + "\nsensitivity: low\n" + extra + "---\n\nbody of " + desc + "\n"
}

func tkStore(t *testing.T) store.Store {
	t.Helper()
	return tkLayers(t, newStore(t))
}

// tkLayers registers the copies tests' layers in st.
func tkLayers(t *testing.T, st store.Store) store.Store {
	t.Helper()
	for _, cfg := range []store.LayerConfig{
		{TenantID: "tenant-1", ID: "org", SourceType: "local", Organization: true, Order: 1},
		{TenantID: "tenant-1", ID: "fin", SourceType: "local", Groups: []string{"finance"}, Order: 2},
		{TenantID: "tenant-1", ID: "bob-notes", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}, Order: 3},
	} {
		if err := st.PutLayerConfig(context.Background(), cfg); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	return st
}

func tkIngest(t *testing.T, st store.Store, layerID string, files map[string]string, mut func(*ingest.Request)) *ingest.Result {
	t.Helper()
	req := ingest.Request{TenantID: "tenant-1", LayerID: layerID, Files: tkFiles(files)}
	if mut != nil {
		mut(&req)
	}
	res, err := ingest.Ingest(context.Background(), st, req)
	if err != nil {
		t.Fatalf("Ingest %s: %v", layerID, err)
	}
	return res
}

// tkFiles lays files out as packages: each ID's source is its ARTIFACT.md,
// or its SKILL.md when the ID ends in /SKILL.md.
func tkFiles(files map[string]string) fstest.MapFS {
	fs := fstest.MapFS{}
	for id, src := range files {
		if strings.HasSuffix(id, "/SKILL.md") {
			fs[id] = &fstest.MapFile{Data: []byte(src)}
			continue
		}
		fs[id+"/ARTIFACT.md"] = &fstest.MapFile{Data: []byte(src)}
	}
	return fs
}

// tkRows renders the stored rows of id as "<version> <layer>", with a
// soft-deleted row marked, in order.
func tkRows(t *testing.T, st store.Store, id string) string {
	t.Helper()
	rows, err := st.ListManifestsIncludingDeleted(context.Background(), "tenant-1")
	if err != nil {
		t.Fatalf("ListManifestsIncludingDeleted: %v", err)
	}
	var out []string
	for _, r := range rows {
		if r.ArtifactID == id {
			s := r.Version + " " + r.Layer
			if r.DeletedAt != nil {
				s += " (deleted)"
			}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// Spec: §4.6 (Same-ID copies), §7.3.1 (Rows of other layers), §4.7 (Version
// immutability invariant) — an ID or a version another layer holds neither
// refuses nor confirms an artifact, whether that row is served, holds other
// bytes, holds the same bytes, is soft-deleted, or is retired: the cycle
// stores the artifact as its layer's own copy, counts it accepted, and
// leaves the other layer's row as it was.
func TestCopies_AnotherLayersRowIsNoAnswer(t *testing.T) {
	t.Parallel()
	for name, fin := range map[string]func(t *testing.T, st store.Store){
		"served, other bytes": func(t *testing.T, st store.Store) {
			tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", "")}, nil)
		},
		"served, other version": func(t *testing.T, st store.Store) {
			tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("3.0.0", "fin", "")}, nil)
		},
		"served, same bytes": func(t *testing.T, st store.Store) {
			tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
		},
		"soft-deleted": func(t *testing.T, st store.Store) {
			tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", ""), "ops/keep": tkArtifact("1.0.0", "keep", "")}, nil)
			tkIngest(t, st, "fin", map[string]string{"ops/keep": tkArtifact("1.0.0", "keep", "")}, nil)
		},
		"retired": func(t *testing.T, st store.Store) {
			if err := st.PutManifest(context.Background(), store.ManifestRecord{TenantID: "tenant-1", Layer: "fin", ArtifactID: "ops/x",
				Version: "1.0.0", ContentHash: "sha256:retired", Type: "context"}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := tkStore(t)
			fin(t, st)
			before := tkRows(t, st, "ops/x")
			res := tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
			got := fmt.Sprintf("accepted=%d idempotent=%d rejected=%d conflicts=%d ingested=%+v",
				res.Accepted, res.Idempotent, len(res.Rejected), len(res.Conflicts), res.Ingested)
			if want := "accepted=1 idempotent=0 rejected=0 conflicts=0 ingested=[{ArtifactID:ops/x Version:1.0.0 Accepted:true}]"; got != want {
				t.Errorf("bob's cycle: %s, want %s (%+v)", got, want, res)
			}
			after := tkRows(t, st, "ops/x")
			want := strings.Join(sortedStrings(append(strings.Split(before, ", "), "1.0.0 bob-notes")), ", ")
			if after != want {
				t.Errorf("rows of ops/x = %q, want %q", after, want)
			}
			if _, err := st.GetManifest(context.Background(), "tenant-1", "bob-notes", "ops/x", "1.0.0"); err != nil {
				t.Errorf("bob's copy is not stored: %v", err)
			}
		})
	}
}

// sortedStrings returns s sorted.
func sortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// Spec: §4.7 (Version immutability invariant), §7.3.1 (Ingest cases) — the
// invariant holds per copy: once each layer stored its copy of ops/x@1.0.0,
// a change of either layer's bytes at that version is
// ingest.immutable_violation naming that layer's own stored hash, and the
// same bytes ingested again are a no-op for each layer.
func TestCopies_ImmutabilityPerCopy(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", "")}, nil)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
	finRow, err := st.GetManifest(context.Background(), "tenant-1", "fin", "ops/x", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	bobRow, err := st.GetManifest(context.Background(), "tenant-1", "bob-notes", "ops/x", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	again := tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
	changed := tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob changed", "")}, nil)
	got := fmt.Sprintf("again idempotent=%d accepted=%d; changed conflicts=%d", again.Idempotent, again.Accepted, len(changed.Conflicts))
	if want := "again idempotent=1 accepted=0; changed conflicts=1"; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
	c := changed.Conflicts[0]
	if c.OldHash != bobRow.ContentHash || c.OldHash == finRow.ContentHash || c.Removed {
		t.Errorf("conflict = %+v, want bob's own hash %s, not fin's %s", c, bobRow.ContentHash, finRow.ContentHash)
	}
}

// Spec: §7.3.1 (Ingest cases), §4.7.6, §4.6 (Same-ID copies) — a
// registry-assigned version derives N from the ingesting layer's rows alone,
// and the duplicate-content rule matches only the layer's own rows: fin's
// three versions of ops/plan leave bob's first ingest at 0.0.0-auto.0, bob's
// bytes equal to one of fin's are no duplicate, and both layers hold
// 0.0.0-auto.0 with different bytes.
func TestCopies_RegistryAssignedVersionPerLayer(t *testing.T) {
	t.Parallel()
	skill := func(body string) map[string]string {
		return map[string]string{"ops/plan/SKILL.md": "---\nname: plan\ndescription: The quarterly plan for the team.\n---\n\n" + body + "\n"}
	}
	st := tkStore(t)
	for _, body := range []string{"plan A", "plan B", "plan C"} {
		tkIngest(t, st, "fin", skill(body), nil)
	}
	first := tkIngest(t, st, "bob-notes", skill("plan B"), nil)
	second := tkIngest(t, st, "bob-notes", skill("plan D"), nil)
	got := fmt.Sprintf("first=%+v second=%+v rejected=%d,%d", first.Ingested, second.Ingested, len(first.Rejected), len(second.Rejected))
	want := "first=[{ArtifactID:ops/plan Version:0.0.0-auto.0 Accepted:true}] second=[{ArtifactID:ops/plan Version:0.0.0-auto.1 Accepted:true}] rejected=0,0"
	if got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
	if rows := tkRows(t, st, "ops/plan"); rows != "0.0.0-auto.0 bob-notes, 0.0.0-auto.0 fin, 0.0.0-auto.1 bob-notes, 0.0.0-auto.1 fin, 0.0.0-auto.2 fin" {
		t.Errorf("rows of ops/plan = %q", rows)
	}
}

// Spec: §7.3.2 (artifact.deprecated), §4.6 (Same-ID copies) — the flip is
// decided per copy: bob's first version of an ID that fin holds
// non-deprecated is born deprecated and emits no artifact.deprecated, and a
// later deprecated version of bob's own copy after a non-deprecated one is a
// flip.
func TestCopies_DeprecationFlipPerCopy(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", "")}, nil)
	var events []string
	record := func(req *ingest.Request) {
		req.PublishEvent = func(_ context.Context, _ core.EventScope, eventType string, data map[string]any) {
			events = append(events, fmt.Sprintf("%s %v", eventType, data["version"]))
		}
		req.AuditEmit = func(eventType, target string, ctx map[string]string) {
			if eventType == "artifact.deprecated" {
				events = append(events, "audit "+eventType+" "+ctx["version"])
			}
		}
	}
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "deprecated: true\n")}, record)
	born := strings.Join(events, "; ")
	events = nil
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("2.0.0", "bob", "")}, record)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("3.0.0", "bob", "deprecated: true\n")}, record)
	flip := strings.Join(events, "; ")
	if born != "artifact.published 1.0.0" {
		t.Errorf("first deprecated copy events = %q, want only artifact.published", born)
	}
	if flip != "artifact.published 2.0.0; artifact.published 3.0.0; artifact.deprecated 3.0.0; audit artifact.deprecated 3.0.0" {
		t.Errorf("flip events = %q", flip)
	}
}

// Spec: §4.7.8, §4.6 (Same-ID copies) — the artifact-count quota counts
// copies: bob's copy of an ID that fin holds is one more copy and is refused
// at the cap, while a new version of a copy bob already holds is not.
func TestCopies_ArtifactCountQuotaCountsCopies(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", "")}, nil)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/own": tkArtifact("1.0.0", "own", "")}, nil)
	capAt := func(req *ingest.Request) { req.ArtifactCountQuota, req.CurrentArtifactCount = 2, 2 }
	res := tkIngest(t, st, "bob-notes", map[string]string{
		"ops/own": tkArtifact("2.0.0", "own", ""),
		"ops/x":   tkArtifact("1.0.0", "bob", ""),
	}, capAt)
	var codes []string
	for _, r := range res.Rejected {
		codes = append(codes, r.ArtifactID+" "+r.Code)
	}
	got := fmt.Sprintf("accepted=%+v rejected=%v", res.Ingested, codes)
	if want := "accepted=[{ArtifactID:ops/own Version:2.0.0 Accepted:true}] rejected=[ops/x quota.artifact_count_exceeded]"; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// otherLayerWorld seeds the fin layer, which bob cannot see, with what a
// world holds: nothing, the ID, the version bob ingests with other bytes, the
// same package, or a soft-deleted row at bob's version.
func otherLayerWorld(t *testing.T, st store.Store, world string) {
	t.Helper()
	switch world {
	case "none":
	case "id":
		tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("7.0.0", "fin", "deprecated: true\n")}, nil)
	case "version":
		tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", ""), "ops/plan/SKILL.md": "---\nname: plan\ndescription: The quarterly plan for the team.\n---\n\nhidden plan\n"}, nil)
	case "package":
		tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", ""), "ops/plan/SKILL.md": "---\nname: plan\ndescription: The quarterly plan for the team.\n---\n\nbob plan\n"}, nil)
	case "removed":
		tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", ""), "ops/keep": tkArtifact("1.0.0", "keep", "")}, nil)
		tkIngest(t, st, "fin", map[string]string{"ops/keep": tkArtifact("1.0.0", "keep", "")}, nil)
	default:
		t.Fatalf("unknown world %q", world)
	}
}

// bobAnswers runs bob's cycles and renders every answer bob observes: each
// result, the change events scoped to his layer, and the audit events of his
// cycles. The times are fixed, so two worlds that differ only in fin's rows
// give byte-identical answers.
func bobAnswers(t *testing.T, st store.Store) string {
	t.Helper()
	var out []string
	when := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	observe := func(req *ingest.Request) {
		req.Clock = fixedClock{when}
		req.PublishEvent = func(_ context.Context, scope core.EventScope, eventType string, data map[string]any) {
			b, _ := json.Marshal(map[string]any{"scope": scope, "type": eventType, "data": data})
			out = append(out, "event "+string(b))
		}
		req.AuditEmit = func(eventType, target string, ctx map[string]string) {
			b, _ := json.Marshal(map[string]any{"type": eventType, "target": target, "ctx": ctx})
			out = append(out, "audit "+string(b))
		}
		req.ArtifactCountQuota, req.CurrentArtifactCount = 10, 1
	}
	for _, files := range []map[string]string{
		{"ops/x": tkArtifact("1.0.0", "bob", ""), "ops/plan/SKILL.md": "---\nname: plan\ndescription: The quarterly plan for the team.\n---\n\nbob plan\n"},
		{"ops/x": tkArtifact("2.0.0", "bob", "deprecated: true\n"), "ops/plan/SKILL.md": "---\nname: plan\ndescription: The quarterly plan for the team.\n---\n\nhidden plan\n"},
		{"ops/x": tkArtifact("1.0.0", "bob changed", "")},
	} {
		res := tkIngest(t, st, "bob-notes", files, observe)
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, "result "+string(b))
	}
	return strings.Join(out, "\n")
}

// fixedClock is a clock that always reads one time.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                         { return c.t }
func (c fixedClock) Since(t time.Time) time.Duration        { return c.t.Sub(t) }
func (c fixedClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Spec: §4.6 (What a caller learns about other layers), §7.3.1 (Rows of
// other layers) — the ingest half of the oracle tests: worlds that differ
// only in whether fin, a layer bob cannot see, holds the ID, the version bob
// ingests, the same package, or a soft-deleted row at that version give bob
// byte-identical ingest results, change events, and audit events across his
// cycles, including a registry-assigned version, a deprecation, a quota, and
// a same-version conflict.
func TestCopies_IngestOracle(t *testing.T) {
	t.Parallel()
	want := bobAnswers(t, tkStore(t))
	for _, world := range []string{"id", "version", "package", "removed"} {
		st := tkStore(t)
		otherLayerWorld(t, st, world)
		if got := bobAnswers(t, st); got != want {
			t.Errorf("world %q changed bob's answers:\n--- without\n%s\n--- with\n%s", world, want, got)
		}
	}
	if !strings.Contains(want, "ingest.immutable_violation") && !strings.Contains(want, `"OldHash"`) {
		t.Errorf("bob's cycles reached no same-version conflict:\n%s", want)
	}
}

// listingRaceStore stores row, a row of another layer at the cycle's version,
// the first time the cycle reads its layer's rows (onGet false) or the first
// time its pre-check reads its own copy of the version (onGet true), which is
// a concurrent ingest of another layer that commits between the cycle's read
// and its commit.
type listingRaceStore struct {
	store.Store
	row   store.ManifestRecord
	onGet bool
	done  bool
}

func (s *listingRaceStore) ListLayerManifests(ctx context.Context, tenantID, layerID string, includeDeleted bool) ([]store.ManifestRecord, error) {
	rows, err := s.Store.ListLayerManifests(ctx, tenantID, layerID, includeDeleted)
	if err == nil && !s.onGet && !s.done {
		s.done = true
		err = s.PutManifest(ctx, s.row)
	}
	return rows, err
}

func (s *listingRaceStore) GetManifest(ctx context.Context, tenantID, layerID, artifactID, version string) (store.ManifestRecord, error) {
	rec, err := s.Store.GetManifest(ctx, tenantID, layerID, artifactID, version)
	if s.onGet && !s.done && artifactID == s.row.ArtifactID {
		s.done = true
		if perr := s.PutManifest(ctx, s.row); perr != nil {
			return rec, perr
		}
	}
	return rec, err
}

// Spec: §4.6 (Same-ID copies), §7.3.1 (Rows of other layers) — a row of
// another layer that a concurrent ingest stores at the cycle's version after
// the cycle read its rows, or between the pre-check and the commit, is that
// layer's copy: the cycle stores its own copy at the authored version, and a
// registry-assigned version stays 0.0.0-auto.0, because the other layer's row
// takes no part in N.
func TestCopies_ConcurrentRowOfAnotherLayerIsNoConflict(t *testing.T) {
	t.Parallel()
	other := store.ManifestRecord{TenantID: "tenant-1", Layer: "other", Type: "agent", ContentHash: "sha256:other"}
	for name, tc := range map[string]struct {
		files   fstest.MapFS
		id, ver string
		onGet   bool
	}{
		"authored, listing": {files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}}, id: "ops/a", ver: "1.0.0"},
		"authored, commit":  {files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}}, id: "ops/a", ver: "1.0.0", onGet: true},
		"assigned, listing": {files: fstest.MapFS{"ops/s/SKILL.md": {Data: []byte(skillBody("s"))}}, id: "ops/s", ver: "0.0.0-auto.0"},
		"assigned, commit":  {files: fstest.MapFS{"ops/s/SKILL.md": {Data: []byte(skillBody("s"))}}, id: "ops/s", ver: "0.0.0-auto.0", onGet: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := other
			row.ArtifactID, row.Version = tc.id, tc.ver
			st := &listingRaceStore{Store: newStore(t), row: row, onGet: tc.onGet}
			res, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: "tenant-1", LayerID: "team", Files: tc.files})
			if err != nil {
				t.Fatalf("Ingest: %v", err)
			}
			if !st.done || res.Accepted != 1 || len(res.Conflicts) != 0 || len(res.Rejected) != 0 || res.Ingested[0].Version != tc.ver {
				t.Errorf("raced=%v result = %+v, want %s accepted at %s", st.done, res, tc.id, tc.ver)
			}
		})
	}
}

// Spec: §4.6 (Same-ID copies), §7.3.1 (Ingest cases) — when another layer
// stores the same bytes at the version while this cycle signs, the cycle
// still stores its own copy and reports it accepted; each layer holds its
// row.
func TestCopies_SameBytesOfAnotherLayerAreOwnCopy(t *testing.T) {
	t.Parallel()
	for _, racer := range []string{"fin", "bob-notes"} {
		st := tkStore(t)
		src := tkArtifact("1.0.0", "same", "")
		raced := false
		res := tkIngest(t, st, "org", map[string]string{"ops/x": src}, func(req *ingest.Request) {
			req.Signer = func(context.Context, string, string) (string, error) {
				if !raced {
					raced = true
					tkIngest(t, st, racer, map[string]string{"ops/x": src}, nil)
				}
				return "sig", nil
			}
		})
		if res.Accepted != 1 || len(res.Conflicts) != 0 || len(res.Rejected) != 0 {
			t.Errorf("racer %s: org cycle = %+v, want ops/x accepted", racer, res)
		}
		if got, want := tkRows(t, st, "ops/x"), strings.Join(sortedStrings([]string{"1.0.0 org", "1.0.0 " + racer}), ", "); got != want {
			t.Errorf("racer %s: rows of ops/x = %q, want %q", racer, got, want)
		}
	}
}

// Spec: §4.6 (Same-ID copies), §7.3.1 (Rows of other layers) — two layers'
// cycles that ingest one (artifact_id, version) with different bytes at the
// same time both succeed, each storing its own copy, on every store. Run with
// -race.
func TestCopies_RacingLayersBothStore(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(t *testing.T) store.Store{
		"memory": func(t *testing.T) store.Store { return tkStore(t) },
		"sqlite": func(t *testing.T) store.Store {
			s, err := store.OpenSQLite(t.TempDir() + "/reg.db")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if err := s.CreateTenant(context.Background(), store.Tenant{ID: "tenant-1"}); err != nil {
				t.Fatal(err)
			}
			return tkLayers(t, s)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			const rounds = 8
			var mu sync.Mutex
			var failures []string
			for round := range rounds {
				id := fmt.Sprintf("ops/race-%d", round)
				var wg sync.WaitGroup
				for _, l := range []string{"org", "fin", "bob-notes"} {
					wg.Add(1)
					go func() {
						defer wg.Done()
						res, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: "tenant-1", LayerID: l,
							Files: tkFiles(map[string]string{id: tkArtifact("1.0.0", l, "")})})
						mu.Lock()
						defer mu.Unlock()
						switch {
						case err != nil:
							failures = append(failures, l+": "+err.Error())
						case res.Accepted != 1 || len(res.Conflicts)+len(res.Rejected) != 0:
							failures = append(failures, fmt.Sprintf("%s: %+v", l, res))
						}
					}()
				}
				wg.Wait()
				if got := tkRows(t, st, id); got != "1.0.0 bob-notes, 1.0.0 fin, 1.0.0 org" {
					failures = append(failures, id+" rows "+got)
				}
			}
			if len(failures) > 0 {
				t.Errorf("racing ingests:\n%s", strings.Join(failures, "\n"))
			}
		})
	}
}

// failingPreCheckStore fails the pre-check's read of the layer's copy.
type failingPreCheckStore struct{ store.Store }

func (failingPreCheckStore) GetManifest(context.Context, string, string, string, string) (store.ManifestRecord, error) {
	return store.ManifestRecord{}, errors.New("store unavailable")
}

// Spec: §7.3.1 — a cycle whose pre-check cannot read the layer's copy of the
// version fails rather than placing the version as if no row held it.
func TestIngest_PreCheckReadFailureFailsTheCycle(t *testing.T) {
	t.Parallel()
	st := failingPreCheckStore{Store: newStore(t)}
	_, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: "tenant-1", LayerID: "team",
		Files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}}})
	if err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Errorf("Ingest = %v, want the store failure", err)
	}
}

// failingListingStore fails the cycle's read of its layer's rows.
type failingListingStore struct{ store.Store }

func (failingListingStore) ListLayerManifests(context.Context, string, string, bool) ([]store.ManifestRecord, error) {
	return nil, errors.New("listing unavailable")
}

// Spec: §7.3.1 (Rows of other layers) — the cycle's one read of its layer's
// rows decides its placement and removals, so a failed read fails the cycle.
func TestIngest_LayerListingFailureFailsTheCycle(t *testing.T) {
	t.Parallel()
	st := failingListingStore{Store: newStore(t)}
	_, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: "tenant-1", LayerID: "team",
		Files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}}})
	if err == nil || !strings.Contains(err.Error(), "listing unavailable") {
		t.Errorf("Ingest = %v, want the listing failure", err)
	}
}
