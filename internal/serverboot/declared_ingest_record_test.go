package serverboot

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// declaredGitStart runs one start that declares the git layer team-finance
// with repo and ref.
func declaredGitStart(t *testing.T, st store.Store, repo, ref string) {
	t.Helper()
	cfg := &Config{declaredLayers: []yamlLayerEntry{{
		ID: "team-finance",
		Source: yamlLayerSource{Git: &yamlGitSource{
			Repo: repo, Ref: ref, ForcePushPolicy: "strict",
		}},
		Visibility: yamlLayerVisibility{Groups: []string{"acme-finance"}},
	}}}
	if _, err := bootstrapDeclaredLayers(st, "default", cfg, nil, nil, false, collocatedVectorIngest{}); err != nil {
		t.Fatalf("bootstrapDeclaredLayers: %v", err)
	}
}

// completeCycle records a completed ingest cycle of layerID at commit ref.
func completeCycle(t *testing.T, st store.Store, layerID, ref string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := st.ClaimLayerIngest(ctx, "default", layerID, "cycle-"+ref); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordLayerIngest(ctx, "default", layerID, "cycle-"+ref, ref, &at); err != nil {
		t.Fatal(err)
	}
}

// ingestRecord renders the source, registration time, and ingest record of
// a stored layer, comparing the times with created and at.
func ingestRecord(t *testing.T, st store.Store, id string, created, at time.Time) string {
	t.Helper()
	lc, err := st.GetLayerConfig(context.Background(), "default", id)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("repo=%s ref=%s created=%v ingested_ref=%s ingested_at=%v",
		lc.Repo, lc.Ref, lc.CreatedAt.Equal(created), lc.LastIngestedRef,
		lc.LastIngestedAt != nil && lc.LastIngestedAt.Equal(at))
}

// Spec: §7.3.1 (Declared layers) — each start writes the declared fields of
// a declared layer, and registers it again only where the store holds it
// soft-deleted. A restart therefore keeps the created_at, last_ingested_ref,
// and last_ingested_at of a live declared git layer, so the first cycle
// after the restart compares its snapshot with the last ingested reference
// and force_push_policy: strict applies to it (§7.3.1 Git fetch). A start
// over a soft-deleted row registers the layer again with no ingest record.
func TestBootstrapDeclaredLayers_RestartKeepsIngestRecord(t *testing.T) {
	st := newMemoryStoreWithTenant(t)
	const repo = "git@github.com:acme/x.git"
	declaredGitStart(t, st, repo, "main")
	first, err := st.GetLayerConfig(context.Background(), "default", "team-finance")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	commit := strings.Repeat("a", 40)
	completeCycle(t, st, "team-finance", commit, at)

	declaredGitStart(t, st, repo, "main")
	got := []string{ingestRecord(t, st, "team-finance", first.CreatedAt, at)}

	if err := st.DeleteLayerConfig(context.Background(), "default", "team-finance"); err != nil {
		t.Fatal(err)
	}
	declaredGitStart(t, st, repo, "main")
	got = append(got, ingestRecord(t, st, "team-finance", first.CreatedAt, at))
	want := strings.Join([]string{
		"repo=" + repo + " ref=main created=true ingested_ref=" + commit + " ingested_at=true",
		"repo=" + repo + " ref=main created=false ingested_ref= ingested_at=false",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("declared layer across starts:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// Spec: §7.3.1 (Declared layers) — a start writes the declared source of a
// live declared layer and no field outside the declaration, so a changed
// `repo` or `ref` keeps created_at, last_ingested_ref, and last_ingested_at,
// as an update that changes `ref` keeps them (§7.3.1 Patch semantics on the
// update body).
func TestBootstrapDeclaredLayers_ChangedSourceKeepsIngestRecord(t *testing.T) {
	st := newMemoryStoreWithTenant(t)
	declaredGitStart(t, st, "git@github.com:acme/x.git", "main")
	first, err := st.GetLayerConfig(context.Background(), "default", "team-finance")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	commit := strings.Repeat("b", 40)
	completeCycle(t, st, "team-finance", commit, at)

	declaredGitStart(t, st, "git@github.com:acme/y.git", "release")
	got := ingestRecord(t, st, "team-finance", first.CreatedAt, at)
	want := "repo=git@github.com:acme/y.git ref=release created=true ingested_ref=" + commit + " ingested_at=true"
	if got != want {
		t.Errorf("declared layer after a source change:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §4.7.11 (Visibility of a path-bootstrapped layer: Start write),
// §7.3.1 (The layer object) — the start write of a live `--layer-path` layer
// keeps the row's created_at and ingest record, so a start whose ingest the
// attestation steps refuse leaves last_ingested_at as the last completed
// cycle recorded it.
func TestWriteStartRow_KeepsIngestRecord(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "one", SourceType: "local", LocalPath: "/one", Public: true}); err != nil {
		t.Fatal(err)
	}
	first, err := st.GetLayerConfig(ctx, "default", "one")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	completeCycle(t, st, "one", "", at)
	cfg := store.LayerConfig{TenantID: "default", ID: "one", SourceType: "local", LocalPath: "/one", CreatedAt: time.Now().UTC()}
	dir := directoryVisibility{vis: layer.Visibility{Public: true}}
	if _, _, _, err := writeStartRowDerived(ctx, st, cfg, fixedStartRow(layer.TrustModeNone), dir, layer.Visibility{Public: true}); err != nil {
		t.Fatalf("writeStartRowDerived: %v", err)
	}
	if got, want := ingestRecord(t, st, "one", first.CreatedAt, at), "repo= ref= created=true ingested_ref= ingested_at=true"; got != want {
		t.Errorf("--layer-path layer after the start write:\n%s\nwant:\n%s", got, want)
	}
}

// unregisterBeforeStartWrite is a store on which an unregister commits
// between the start's write that finds the declared layer live and its write
// over the live row, unregisters times. With restore set, a restore commits
// after that write as well, so the next attempt finds the layer live again.
type unregisterBeforeStartWrite struct {
	store.Store
	unregisters int
	restore     bool
}

func (s *unregisterBeforeStartWrite) PutDeclaredLayerConfig(ctx context.Context, cfg store.LayerConfig) error {
	if s.unregisters == 0 {
		return s.Store.PutDeclaredLayerConfig(ctx, cfg)
	}
	s.unregisters--
	if err := s.DeleteLayerConfig(ctx, cfg.TenantID, cfg.ID); err != nil {
		return err
	}
	err := s.Store.PutDeclaredLayerConfig(ctx, cfg)
	if s.restore {
		if rerr := s.RestoreLayerConfig(ctx, cfg.TenantID, cfg.ID); rerr != nil {
			return rerr
		}
	}
	return err
}

// Spec: §7.3.1 (Declared layers), §8.4 — a start registers a declared layer
// again where the store holds it soft-deleted. When an unregister commits
// between the start's two writes, the start registers the layer on its next
// attempt and resets the layer's vectors after that write. A start whose
// write over the live row meets an unregister at each attempt stops with an
// error naming the count and resets nothing.
func TestRegisterAndReset_UnregisteredBetweenWrites(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		unregisters int
		restore     bool
		want        string
	}{
		{unregisters: 1, want: "err=<nil> resets=1 live=true"},
		{unregisters: startVisibilityRetries, restore: true, want: "err=the stored layer changed during each of 5 attempts resets=0 live=true"},
	} {
		st := &unregisterBeforeStartWrite{Store: newMemoryStoreWithTenant(t), unregisters: tc.unregisters, restore: tc.restore}
		cfg := store.LayerConfig{TenantID: "default", ID: "org", SourceType: "local", LocalPath: "/org", Declared: true}
		if err := st.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		resets := 0
		err := registerAndReset(ctx, st, func(context.Context, string, string) { resets++ }, cfg)
		_, gerr := st.GetLayerConfig(ctx, "default", "org")
		if got := fmt.Sprintf("err=%v resets=%d live=%v", err, resets, gerr == nil); got != tc.want {
			t.Errorf("unregisters=%d: %s, want %s", tc.unregisters, got, tc.want)
		}
	}
}

// recordIngestFails is a store whose RecordLayerIngest returns err.
type recordIngestFails struct {
	store.Store
	err error
}

func (s recordIngestFails) RecordLayerIngest(context.Context, string, string, string, string, *time.Time) error {
	return s.err
}

// Spec: §7.3.1 (Removed artifacts), §4.7.11 (Startup ingest) — a startup
// ingest records its completion only while its claim is the latest, so a
// record that a later claim superseded leaves the start running, and a store
// failure while recording aborts the start of a declared layer and of a
// `--layer-path` layer with an error that names the layer.
func TestStartupIngests_RecordFailures(t *testing.T) {
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: ".registry-config", Content: "multi_layer: true\nlayer_order: [one]\n"},
		testharness.WriteTreeOption{Path: "one/a/ARTIFACT.md", Content: artifactBody},
	)
	cfg := &Config{declaredLayers: []yamlLayerEntry{{
		ID:     "org-defaults",
		Source: yamlLayerSource{Local: &yamlLocalSource{Path: declaredLocalTree(t, "policy")}},
	}}}
	var got []string
	for _, rerr := range []error{store.ErrIngestSuperseded, errStartStore} {
		st := recordIngestFails{Store: newMemoryStoreWithTenant(t), err: rerr}
		_, derr := bootstrapDeclaredLayers(st, "default", cfg, nil, nil, false, collocatedVectorIngest{})
		_, perr := bootstrapLayerPath(st, "default", root, layer.Visibility{Public: true}, 1, true, nil, "", nil, false, collocatedVectorIngest{}, false, nil, bootstrapTrust{})
		got = append(got, fmt.Sprintf("declared=%v path=%v", derr, perr))
	}
	want := strings.Join([]string{
		"declared=<nil> path=<nil>",
		"declared=record the ingest of layer org-defaults: store down path=record the ingest of layer one: store down",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("startup ingest records:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
