package ingest_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// The takeover tests use one tenant with two admin-defined layers, org and
// fin, and bob's user-defined layer bob-notes.

func tkArtifact(version, desc, extra string) string {
	return "---\ntype: agent\nversion: " + version + "\ndescription: " + desc + "\nsensitivity: low\n" + extra + "---\n\nbody of " + desc + "\n"
}

func tkStore(t *testing.T) store.Store {
	t.Helper()
	st := newStore(t)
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

// tkFiles lays files out as packages: each ID's source is its ARTIFACT.md.
func tkFiles(files map[string]string) fstest.MapFS {
	fs := fstest.MapFS{}
	for id, src := range files {
		fs[id+"/ARTIFACT.md"] = &fstest.MapFile{Data: []byte(src)}
	}
	return fs
}

// tkRows renders the stored rows of id as "<version> <layer>", with a
// soft-deleted row marked, in version order.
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

// Spec: §4.6 (Collisions), §4.7.3 — the takeover deletes the dependency edges
// recorded for the ID, so an edge a user-defined layer declared is not read as
// an edge of the admin-defined layer's artifact.
func TestTakeover_DeletesTheUserLayersEdges(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	ctx := context.Background()
	tkIngest(t, st, "org", map[string]string{"ops/y": tkArtifact("1.0.0", "target", "")}, nil)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "delegates_to: [ops/y]\n")}, nil)
	res := tkIngest(t, st, "org", map[string]string{
		"ops/y": tkArtifact("1.0.0", "target", ""),
		"ops/x": tkArtifact("2.0.0", "org", ""),
	}, nil)
	if res.Accepted != 1 {
		t.Fatalf("org cycle = %+v, want ops/x accepted", res)
	}
	edges, err := st.DependentsOf(ctx, "tenant-1", "ops/y")
	if err != nil {
		t.Fatalf("DependentsOf: %v", err)
	}
	if len(edges) != 0 {
		t.Errorf("dependents of ops/y = %+v, want none: org's ops/x declares no edge", edges)
	}
}

// Spec: §4.6 (Collisions), §4.7.3 — a takeover whose version the admin layer
// already holds unchanged still writes that version's edges after deleting
// the ones recorded for the ID.
func TestTakeover_UnchangedVersionKeepsItsEdges(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	ctx := context.Background()
	org := map[string]string{
		"ops/y": tkArtifact("1.0.0", "target", ""),
		"ops/x": tkArtifact("1.0.0", "org", "delegates_to: [ops/y]\n"),
	}
	tkIngest(t, st, "org", org, nil)
	// A row bob-notes stored beside org's, as a cycle racing an earlier
	// takeover leaves it.
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "tenant-1", ArtifactID: "ops/x", Version: "0.5.0",
		Layer: "bob-notes", ContentHash: "sha256:bob", Type: "agent"}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	res := tkIngest(t, st, "org", org, nil)
	if res.Idempotent != 2 {
		t.Fatalf("org cycle = %+v, want both unchanged", res)
	}
	if got := tkRows(t, st, "ops/x"); got != "1.0.0 org" {
		t.Errorf("rows of ops/x = %q, want only org's", got)
	}
	edges, err := st.DependentsOf(ctx, "tenant-1", "ops/y")
	if err != nil || len(edges) != 1 || edges[0].From != "ops/x" {
		t.Errorf("dependents of ops/y = %+v, %v; want org's ops/x edge", edges, err)
	}
}

// Spec: §4.6 (Collisions) — when the store refuses the admin layer's version,
// the takeover transaction deletes nothing, so the user-defined layer's rows
// stay. Here a hidden admin layer removed the version, which holds it.
func TestTakeover_RefusedVersionLeavesTheUserRows(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", "")}, nil)
	tkIngest(t, st, "fin", map[string]string{"ops/other": tkArtifact("1.0.0", "other", "")}, nil)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("2.0.0", "bob", "")}, nil)
	res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, nil)
	if res.Accepted != 0 {
		t.Fatalf("org cycle = %+v, want ops/x refused", res)
	}
	if got, want := tkRows(t, st, "ops/x"), "1.0.0 fin (deleted), 2.0.0 bob-notes"; got != want {
		t.Errorf("rows of ops/x = %q, want %q", got, want)
	}
}

// Spec: §4.6 (Collisions) — a user-defined layer's row stored after the
// admin cycle read the rows, here inside the cycle's signing, is taken in the
// same transaction, so the admin version is stored and the racing row is
// gone.
func TestTakeover_RacingUserRowIsTaken(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
	raced := false
	res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, func(req *ingest.Request) {
		req.Signer = func(context.Context, string) (string, error) {
			if !raced {
				raced = true
				tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
			}
			return "sig", nil
		}
	})
	if res.Accepted != 1 || len(res.Conflicts) != 0 || len(res.Rejected) != 0 {
		t.Errorf("org cycle = %+v, want ops/x accepted", res)
	}
	if got := tkRows(t, st, "ops/x"); got != "1.0.0 org" {
		t.Errorf("rows of ops/x = %q, want only org's", got)
	}
}

// Spec: §4.6 (Collisions), §4.7, §7.3.1 — the takeover deletes the outbox
// entries and the overlap records of the deleted versions and the overlap
// computation of the ID, so neither the outbox drain nor the overlap report
// carries the user-defined layer's text into the admin artifact.
func TestTakeover_DeletesOutboxAndOverlapEntries(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	ctx := context.Background()
	outbox := func(req *ingest.Request) { req.UseVectorOutbox = true }
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("0.9.0", "bob older", "")}, outbox)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob text", "")}, outbox)
	tkIngest(t, st, "org", map[string]string{"ops/z": tkArtifact("1.0.0", "zeta", "")}, nil)
	now := time.Now().UTC()
	if err := st.ReplaceOverlapRecords(ctx, "tenant-1",
		store.OverlapComputation{ArtifactID: "ops/x", Version: "1.0.0", ComputedAt: now},
		[]store.OverlapRecord{{Owner: "ops/x", OwnerVersion: "1.0.0", Peer: "ops/z", PeerVersion: "1.0.0", Similarity: 0.9, ComputedAt: now}}); err != nil {
		t.Fatalf("ReplaceOverlapRecords x: %v", err)
	}
	if err := st.ReplaceOverlapRecords(ctx, "tenant-1",
		store.OverlapComputation{ArtifactID: "ops/z", Version: "1.0.0", ComputedAt: now},
		[]store.OverlapRecord{{Owner: "ops/z", OwnerVersion: "1.0.0", Peer: "ops/x", PeerVersion: "0.9.0", Similarity: 0.9, ComputedAt: now}}); err != nil {
		t.Fatalf("ReplaceOverlapRecords z: %v", err)
	}
	tkIngest(t, st, "org", map[string]string{
		"ops/z": tkArtifact("1.0.0", "zeta", ""),
		"ops/x": tkArtifact("2.0.0", "org text", ""),
	}, outbox)

	keys, err := st.(store.VectorOutbox).ListVectorPendingKeys(ctx, "tenant-1")
	if err != nil {
		t.Fatalf("ListVectorPendingKeys: %v", err)
	}
	var pending []string
	for _, k := range keys {
		if k.ArtifactID == "ops/x" {
			pending = append(pending, k.Version)
		}
	}
	sort.Strings(pending)
	if strings.Join(pending, ",") != "2.0.0" {
		t.Errorf("outbox entries of ops/x = %v, want only org's 2.0.0", pending)
	}
	recs, err := st.ListOverlapRecords(ctx, "tenant-1")
	if err != nil {
		t.Fatalf("ListOverlapRecords: %v", err)
	}
	for _, r := range recs {
		if r.Owner == "ops/x" || r.Peer == "ops/x" {
			t.Errorf("overlap record %+v names a deleted version of ops/x", r)
		}
	}
	comps, err := st.ListOverlapComputations(ctx, "tenant-1")
	if err != nil {
		t.Fatalf("ListOverlapComputations: %v", err)
	}
	for _, c := range comps {
		if c.ArtifactID == "ops/x" {
			t.Errorf("overlap computation %+v of ops/x survived the takeover", c)
		}
	}
}

// Spec: §4.6 (Collisions), §4.7 — the takeover deletes the vectors of the
// deleted versions under the user-defined layer they were written for, so a
// failed embedding of the admin version leaves no vector of the user-defined
// layer's text under the key, and no older user-layer vector stays in the
// index. The index keys each vector by its layer, as Pinecone does.
func TestTakeover_DeletesTheUserLayersVectors(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	index := map[string]string{}
	vectors := func(fail bool) func(*ingest.Request) {
		return func(req *ingest.Request) {
			var text string
			req.Embedder = func(_ context.Context, t string) ([]float32, error) {
				if fail {
					return nil, errors.New("embedding provider down")
				}
				text = t
				return []float32{1}, nil
			}
			req.VectorPut = func(_ context.Context, _, layerID, id, version string, _ []float32) error {
				index[layerID+"|"+id+"@"+version] = text
				return nil
			}
			req.VectorDelete = func(_ context.Context, _, layerID, id, version string) error {
				delete(index, layerID+"|"+id+"@"+version)
				return nil
			}
		}
	}
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob text", "")}, vectors(false))
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("0.9.0", "bob older", "")}, vectors(false))
	res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org text", "")}, vectors(true))
	if res.Accepted != 1 || len(res.EmbeddingFailures) != 1 {
		t.Fatalf("org cycle = %+v, want ops/x accepted with a failed embedding", res)
	}
	if len(index) != 0 {
		t.Errorf("vector index = %v, want no vector of bob-notes", index)
	}
}

// Spec: §4.6 (Collisions), §8.1 — the takeover records one artifact.taken
// audit event per user-defined layer, naming the artifact, both layers, and
// the deleted versions.
func TestTakeover_RecordsTheAuditEvent(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, nil)
	tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("0.9.0", "bob older", "")}, nil)
	var events []string
	tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("2.0.0", "org", "")}, func(req *ingest.Request) {
		req.AuditEmit = func(eventType, target string, fields map[string]string) {
			if eventType == "artifact.taken" {
				events = append(events, target+" "+fields["layer"]+" "+fields["from_layer"]+" "+fields["versions"])
			}
		}
	})
	if strings.Join(events, "|") != "ops/x org bob-notes 0.9.0,1.0.0" {
		t.Errorf("artifact.taken events = %q, want one naming ops/x, org, bob-notes, and 0.9.0,1.0.0", events)
	}
}
