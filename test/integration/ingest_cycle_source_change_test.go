package integration

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// seedGitCycleLayer creates tenant t and the git layer team on st, on ref
// main, and runs a first cycle over files at reference r0, which records r0.
func seedGitCycleLayer(t *testing.T, st store.Store, files fstest.MapFS) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	cfg := store.LayerConfig{TenantID: "t", ID: "team", SourceType: "git", Repo: "https://git.acme.com/acme/team.git", Ref: "main", Order: 1}
	if err := st.PutLayerConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.SourceIngestWithOptions(ctx, st, &cycleOrderProvider{files: files, ref: "r0"}, cfg, ingest.SourceIngestOptions{}); err != nil {
		t.Fatalf("first cycle: %v", err)
	}
}

// sourceChangeWriters are the layer writes that clear the claim of a cycle in
// flight: an update that changes the ref, a start that writes another ref,
// and a register under the ID of the live layer.
var sourceChangeWriters = []struct {
	name  string
	write func(ctx context.Context, st store.Store, lc store.LayerConfig) error
}{
	{"update", func(ctx context.Context, st store.Store, lc store.LayerConfig) error {
		lc.Ref = "release"
		return st.PutLayerConfigKeepingVisibility(ctx, lc)
	}},
	{"start", func(ctx context.Context, st store.Store, lc store.LayerConfig) error {
		lc.Ref, lc.Declared = "release", true
		return st.PutDeclaredLayerConfig(ctx, lc)
	}},
	{"register", func(ctx context.Context, st store.Store, lc store.LayerConfig) error {
		_, err := st.RegisterLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "git",
			Repo: lc.Repo, Ref: "main", Order: lc.Order}, &lc, false)
		return err
	}},
}

// Spec: §7.3.1 (Removed artifacts, Patch semantics on the update body,
// Declared layers) — a cycle in flight when an update changes the layer's
// ref, a start writes another ref, or a register lands under the layer's ID,
// on another replica, fails its next check as a superseded cycle does: it
// stores nothing of its snapshot, records no reference, and answers
// superseded. The layer keeps the empty reference the write left.
func TestIngestCycles_SourceChangeSupersedesTheCycleInFlight(t *testing.T) {
	for _, pair := range replicaPairs(t) {
		for _, w := range sourceChangeWriters {
			t.Run(pair.name+"/"+w.name, func(t *testing.T) {
				ctx := context.Background()
				stA, stB := pair.open(t)
				onlyA := fstest.MapFS{"a/ARTIFACT.md": cycleOrderManifest("runbook for the ingest worker")}
				seedGitCycleLayer(t, stA, onlyA)
				cfg, err := stA.GetLayerConfig(ctx, "t", "team")
				if err != nil {
					t.Fatal(err)
				}

				both := fstest.MapFS{
					"a/ARTIFACT.md": cycleOrderManifest("runbook for the ingest worker"),
					"b/ARTIFACT.md": cycleOrderManifest("checklist for the on-call handover"),
				}
				inFlight := &cycleOrderProvider{files: both, ref: "r1", taken: make(chan struct{}), release: make(chan struct{})}
				done := make(chan cycleOutcome, 1)
				go func() {
					res, err := ingest.SourceIngestWithOptions(ctx, stA, inFlight, cfg, ingest.SourceIngestOptions{CycleLocks: ingest.NewCycleLocks()})
					done <- cycleOutcome{res, err}
				}()
				<-inFlight.taken
				read, err := stB.GetLayerConfig(ctx, "t", "team")
				if err != nil {
					t.Fatal(err)
				}
				if err := w.write(ctx, stB, read); err != nil {
					t.Fatalf("%s: %v", w.name, err)
				}
				close(inFlight.release)
				out := <-done

				if out.err != nil || !out.res.Superseded || out.res.Accepted != 0 {
					t.Errorf("cycle in flight = %+v, %v; want superseded with nothing stored", out.res, out.err)
				}
				if _, err := stA.GetManifest(ctx, "t", "team", "b", "1.0.0"); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("GetManifest(b) = %v, want not found: the superseded cycle stores nothing", err)
				}
				if lc, err := stA.GetLayerConfig(ctx, "t", "team"); err != nil || lc.LastIngestedRef != "" {
					t.Errorf("last_ingested_ref = %q (%v), want empty: no cycle records a reference after the write", lc.LastIngestedRef, err)
				}
			})
		}
	}
}

// refRecorder is a provider that records the source configuration a cycle
// hands to Snapshot and serves files at ref.
type refRecorder struct {
	files fstest.MapFS
	ref   string
	got   source.LayerConfig
}

func (p *refRecorder) ID() string                   { return "fake" }
func (p *refRecorder) Trigger() source.TriggerModel { return source.TriggerManual }
func (p *refRecorder) Snapshot(_ context.Context, cfg source.LayerConfig) (*source.Snapshot, error) {
	p.got = cfg
	return &source.Snapshot{Reference: p.ref, Files: p.files}, nil
}

// Spec: §7.3.1 (Removed artifacts, Snapshot) — a cycle whose caller read the
// layer before an update changed its ref, and that claims the layer after the
// update, snapshots the new ref and makes no force-push comparison, because
// it takes the source and the prior reference from the layer as its claim
// finds it. It then records the commit of the new ref.
func TestIngestCycles_ClaimAfterARefChangeSnapshotsTheNewRef(t *testing.T) {
	for _, pair := range replicaPairs(t) {
		t.Run(pair.name, func(t *testing.T) {
			ctx := context.Background()
			stA, stB := pair.open(t)
			files := fstest.MapFS{"a/ARTIFACT.md": cycleOrderManifest("runbook for the ingest worker")}
			seedGitCycleLayer(t, stA, files)
			stale, err := stA.GetLayerConfig(ctx, "t", "team")
			if err != nil {
				t.Fatal(err)
			}
			moved := stale
			moved.Ref = "release"
			if err := stB.PutLayerConfigKeepingVisibility(ctx, moved); err != nil {
				t.Fatal(err)
			}
			p := &refRecorder{files: files, ref: "r9"}
			res, err := ingest.SourceIngestWithOptions(ctx, stA, p, stale, ingest.SourceIngestOptions{})
			if err != nil || res.Superseded {
				t.Fatalf("cycle = %+v, %v; want completed", res, err)
			}
			if p.got.Ref != "release" || p.got.PriorRef != "" {
				t.Errorf("snapshot ref = %q prior %q, want release with no prior reference", p.got.Ref, p.got.PriorRef)
			}
			if lc, err := stA.GetLayerConfig(ctx, "t", "team"); err != nil || lc.LastIngestedRef != "r9" {
				t.Errorf("last_ingested_ref = %q (%v), want r9", lc.LastIngestedRef, err)
			}
		})
	}
}
